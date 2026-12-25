package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

const (
	iqShowcaseFailureKeep = 100
	// iqShowcasePromptRevKeep is how many site-wide prompt versions an item
	// keeps cards of.
	iqShowcasePromptRevKeep = 5
	iqShowcaseTxAttempts    = 3
	iqShowcasePromptLock    = `SELECT pg_advisory_xact_lock(hashtextextended('iq_showcase_prompt', 0))`
)

type iqShowcaseRepository struct {
	db      *sql.DB
	keySlot chan struct{} // see WithMonitorKey
}

func NewIQShowcaseRepository(db *sql.DB) service.IQShowcaseRepository {
	return &iqShowcaseRepository{db: db, keySlot: make(chan struct{}, 1)}
}

// inTx runs fn in a transaction and repeats it when PostgreSQL picked it as
// a deadlock or serialization victim, so a paid round is not lost to one.
//
// Lock order everywhere: prompt advisory lock, item row, question set row,
// group lease row.
func (r *iqShowcaseRepository) inTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	var err error
	for attempt := 0; attempt < iqShowcaseTxAttempts; attempt++ {
		err = r.tryTx(ctx, fn)
		var pqErr *pq.Error
		if !errors.As(err, &pqErr) || (pqErr.Code != "40P01" && pqErr.Code != "40001") {
			return err
		}
	}
	return err
}

func (r *iqShowcaseRepository) tryTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

type iqShowcaseQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// ---- items ----

const iqShowcaseItemColumns = `i.id, i.title, i.group_id, i.api_key_id, i.protocol, i.model, i.prompt, i.prompt_rev,
	i.reasoning_effort, i.max_output_tokens, i.svg_enabled, i.interval_minutes, i.next_run_at, i.max_cards,
	i.enabled, i.public, i.sort_order, i.config_rev,
	i.logic_enabled, COALESCE(i.logic_set_id, 0), i.logic_interval_minutes, i.logic_next_run_at, i.logic_rev, i.logic_state_ver,
	i.alert_low_enabled, i.alert_invalid_enabled, i.alert_threshold, i.alert_low_rounds, i.alert_invalid_rounds,
	i.alert_state, i.alert_rev, i.consecutive_low, i.consecutive_invalid, i.alert_pending_kind, i.alert_told,
	i.created_at, i.updated_at`

const iqShowcaseItemSelect = `
	SELECT ` + iqShowcaseItemColumns + `,
	       COALESCE(g.name, ''), COALESCE(g.platform, ''),
	       k.name, k.key, k.group_id, k.status, k.expires_at, k.quota, k.quota_used, COALESCE(u.role, ''), COALESCE(u.status, ''),
	       COALESCE(l.check_kind, ''),
	       lr.created_at, lr.success, COALESCE(lr.error, ''),
	       (SELECT COUNT(*) FROM iq_showcase_results r
	         WHERE r.item_id = i.id AND r.success AND r.group_id = i.group_id),
	       (SELECT COUNT(*) FROM iq_showcase_results r
	         WHERE r.item_id = i.id AND NOT r.success AND r.created_at > NOW() - INTERVAL '24 hours')
	FROM iq_showcase_items i
	LEFT JOIN groups g ON g.id = i.group_id
	LEFT JOIN api_keys k ON k.id = i.api_key_id AND k.deleted_at IS NULL
	LEFT JOIN users u ON u.id = k.user_id AND u.deleted_at IS NULL
	LEFT JOIN LATERAL (
	    -- An item that was moved while running may hold a lease in both groups.
	    SELECT gl.check_kind FROM iq_showcase_group_leases gl
	    WHERE gl.item_id = i.id AND gl.lease_until > NOW()
	    ORDER BY gl.group_id = i.group_id DESC, gl.group_id LIMIT 1
	) l ON TRUE
	LEFT JOIN LATERAL (
	    SELECT r.created_at, r.success, r.error FROM iq_showcase_results r
	    WHERE r.item_id = i.id AND r.group_id = i.group_id AND r.config_rev = i.config_rev
	    ORDER BY r.created_at DESC, r.id DESC LIMIT 1
	) lr ON TRUE`

func scanIQShowcaseItemCore(row rowScanner, extra ...any) (*service.IQShowcaseItem, error) {
	it := &service.IQShowcaseItem{}
	var keyID, promptRev sql.NullInt64
	dest := []any{&it.ID, &it.Title, &it.GroupID, &keyID, &it.Protocol, &it.Model, &it.Prompt, &promptRev,
		&it.ReasoningEffort, &it.MaxOutputTokens, &it.SVGEnabled, &it.IntervalMinutes, &it.NextRunAt, &it.MaxCards,
		&it.Enabled, &it.Public, &it.SortOrder, &it.ConfigRev,
		&it.LogicEnabled, &it.LogicSetID, &it.LogicIntervalMinutes, &it.LogicNextRunAt, &it.LogicRev, &it.LogicStateVer,
		&it.AlertLowEnabled, &it.AlertInvalidEnabled, &it.AlertThreshold, &it.AlertLowRounds, &it.AlertInvalidRounds,
		&it.AlertState, &it.AlertRev, &it.ConsecutiveLow, &it.ConsecutiveInvalid, &it.AlertPendingKind, &it.AlertTold,
		&it.CreatedAt, &it.UpdatedAt}
	if err := row.Scan(append(dest, extra...)...); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, service.ErrIQShowcaseItemNotFound
		}
		return nil, err
	}
	it.APIKeyID, it.PromptRev = iqNullInt64(keyID), iqNullInt(promptRev)
	return it, nil
}

func iqNullInt64(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	return &v.Int64
}

func iqNullInt(v sql.NullInt64) *int {
	if !v.Valid {
		return nil
	}
	n := int(v.Int64)
	return &n
}

func iqNullTime(v sql.NullTime) *time.Time {
	if !v.Valid {
		return nil
	}
	return &v.Time
}

func scanIQShowcaseItem(row rowScanner) (*service.IQShowcaseItem, error) {
	var groupName, groupPlatform, role, userStatus, running, lastError string
	var keyName, rawKey, keyStatus sql.NullString
	var keyGroup sql.NullInt64
	var keyExpires, lastAt sql.NullTime
	var quota, quotaUsed sql.NullFloat64
	var lastOK sql.NullBool
	var successCards, failures int
	it, err := scanIQShowcaseItemCore(row, &groupName, &groupPlatform,
		&keyName, &rawKey, &keyGroup, &keyStatus, &keyExpires, &quota, &quotaUsed, &role, &userStatus,
		&running, &lastAt, &lastOK, &lastError, &successCards, &failures)
	if err != nil {
		return nil, err
	}
	it.GroupName, it.GroupPlatform, it.APIKeyName = groupName, groupPlatform, keyName.String
	it.APIKeyMasked = maskIQShowcaseKey(rawKey.String)
	var key *service.IQShowcaseRunKey
	if rawKey.Valid {
		key = &service.IQShowcaseRunKey{GroupID: iqNullInt64(keyGroup), Status: keyStatus.String, ExpiresAt: iqNullTime(keyExpires),
			Quota: quota.Float64, QuotaUsed: quotaUsed.Float64, UserRole: role, UserStatus: userStatus}
	}
	it.KeyProblem = service.IQShowcaseKeyProblem(key, it.GroupID, time.Now())
	it.RunningCheck = running
	it.LastResultAt, it.LastError = iqNullTime(lastAt), lastError
	if lastOK.Valid {
		it.LastSuccess = &lastOK.Bool
	}
	it.SuccessCards, it.RecentFailures = successCards, failures
	return it, nil
}

// maskIQShowcaseKey keeps only the last four characters of a key.
func maskIQShowcaseKey(key string) string {
	if key == "" {
		return ""
	}
	if len(key) <= 8 {
		return "****"
	}
	prefix := ""
	if len(key) > 3 && key[:3] == "sk-" {
		prefix = "sk-"
	}
	return prefix + "…" + key[len(key)-4:]
}

func (r *iqShowcaseRepository) ListItems(ctx context.Context) ([]*service.IQShowcaseItem, error) {
	rows, err := r.db.QueryContext(ctx, iqShowcaseItemSelect+` ORDER BY i.group_id, i.sort_order, i.id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []*service.IQShowcaseItem{}
	for rows.Next() {
		it, err := scanIQShowcaseItem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func (r *iqShowcaseRepository) GetItem(ctx context.Context, id int64) (*service.IQShowcaseItem, error) {
	return scanIQShowcaseItem(r.db.QueryRowContext(ctx, iqShowcaseItemSelect+` WHERE i.id = $1`, id))
}

// useCurrentPrompt points the item at the current site-wide prompt. The
// caller holds the prompt lock.
func useCurrentPrompt(ctx context.Context, tx *sql.Tx, it *service.IQShowcaseItem) error {
	p, err := currentIQShowcasePrompt(ctx, tx)
	if err != nil {
		return err
	}
	if p == nil {
		return errors.New("the site-wide drawing prompt is not set up yet")
	}
	it.Prompt, it.PromptRev = p.Prompt, &p.Rev
	return nil
}

func (r *iqShowcaseRepository) CreateItem(ctx context.Context, it *service.IQShowcaseItem, globalPrompt bool) (*service.IQShowcaseItem, error) {
	var id int64
	err := r.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, iqShowcasePromptLock); err != nil {
			return err
		}
		it.PromptRev = nil
		if globalPrompt {
			if err := useCurrentPrompt(ctx, tx, it); err != nil {
				return err
			}
		}
		return tx.QueryRowContext(ctx, `
			INSERT INTO iq_showcase_items (title, group_id, api_key_id, protocol, model, prompt, prompt_rev, reasoning_effort,
				max_output_tokens, svg_enabled, interval_minutes, max_cards, enabled, public, sort_order,
				logic_enabled, logic_set_id, logic_interval_minutes,
				alert_low_enabled, alert_invalid_enabled, alert_threshold, alert_low_rounds, alert_invalid_rounds)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, NULLIF($17::bigint, 0), $18, $19, $20, $21, $22, $23)
			RETURNING id`,
			it.Title, it.GroupID, it.APIKeyID, it.Protocol, it.Model, it.Prompt, it.PromptRev, it.ReasoningEffort,
			it.MaxOutputTokens, it.SVGEnabled, it.IntervalMinutes, it.MaxCards, it.Enabled, it.Public, it.SortOrder,
			it.LogicEnabled, it.LogicSetID, it.LogicIntervalMinutes,
			it.AlertLowEnabled, it.AlertInvalidEnabled, it.AlertThreshold, it.AlertLowRounds, it.AlertInvalidRounds).Scan(&id)
	})
	if err != nil {
		return nil, err
	}
	return r.GetItem(ctx, id)
}

func lockIQShowcaseItem(ctx context.Context, tx *sql.Tx, id int64) (*service.IQShowcaseItem, error) {
	return scanIQShowcaseItemCore(tx.QueryRowContext(ctx, `SELECT `+iqShowcaseItemColumns+` FROM iq_showcase_items i WHERE i.id = $1 FOR UPDATE`, id))
}

func (r *iqShowcaseRepository) UpdateItem(ctx context.Context, id int64, edit func(*service.IQShowcaseItem) (*service.IQShowcaseItem, bool, error)) (*service.IQShowcaseItem, error) {
	err := r.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, iqShowcasePromptLock); err != nil {
			return err
		}
		cur, err := lockIQShowcaseItem(ctx, tx, id)
		if err != nil {
			return err
		}
		before := *cur
		next, globalPrompt, err := edit(cur)
		if err != nil {
			return err
		}
		if globalPrompt {
			if err := useCurrentPrompt(ctx, tx, next); err != nil {
				return err
			}
		} else {
			next.PromptRev = nil
		}
		if err := writeIQShowcaseItem(ctx, tx, &before, next); err != nil {
			return err
		}
		return pruneIQShowcaseCards(ctx, tx, id)
	})
	if err != nil {
		return nil, err
	}
	return r.GetItem(ctx, id)
}

// writeIQShowcaseItem stores next over before (the locked row).
func writeIQShowcaseItem(ctx context.Context, tx *sql.Tx, before, next *service.IQShowcaseItem) error {
	change := service.CompareIQShowcaseItems(before, next)
	_, err := tx.ExecContext(ctx, `
		UPDATE iq_showcase_items SET
			title = $2, group_id = $3, api_key_id = $4, protocol = $5, model = $6, prompt = $7, prompt_rev = $8,
			reasoning_effort = $9, max_output_tokens = $10, svg_enabled = $11, max_cards = $12, enabled = $13,
			public = $14, sort_order = $15, logic_enabled = $16, logic_set_id = NULLIF($17::bigint, 0),
			alert_low_enabled = $18, alert_invalid_enabled = $19, alert_threshold = $20, alert_low_rounds = $21,
			alert_invalid_rounds = $22,
			next_run_at = LEAST(next_run_at, NOW() + make_interval(mins => $23::int)), interval_minutes = $23,
			logic_next_run_at = CASE WHEN $26 THEN NOW()
				ELSE LEAST(logic_next_run_at, NOW() + make_interval(mins => $24::int)) END,
			logic_interval_minutes = $24,
			config_rev = config_rev + CASE WHEN $25 THEN 1 ELSE 0 END,
			logic_rev = logic_rev + CASE WHEN $26 THEN 1 ELSE 0 END,
			alert_rev = alert_rev + CASE WHEN $27 THEN 1 ELSE 0 END,
			updated_at = NOW()
		WHERE id = $1`,
		before.ID, next.Title, next.GroupID, next.APIKeyID, next.Protocol, next.Model, next.Prompt, next.PromptRev,
		next.ReasoningEffort, next.MaxOutputTokens, next.SVGEnabled, next.MaxCards, next.Enabled,
		next.Public, next.SortOrder, next.LogicEnabled, next.LogicSetID,
		next.AlertLowEnabled, next.AlertInvalidEnabled, next.AlertThreshold, next.AlertLowRounds, next.AlertInvalidRounds,
		next.IntervalMinutes, next.LogicIntervalMinutes,
		change.Drawing, change.Measurement, change.Alert)
	if err != nil {
		return err
	}
	if change.Measurement || change.Alert {
		_, err = tx.ExecContext(ctx, `
			UPDATE iq_showcase_items SET `+iqShowcaseResetAlert+` WHERE id = $1`, before.ID)
	}
	return err
}

const iqShowcaseClearPending = `alert_pending_kind = '', alert_pending_body = '', alert_pending_attempts = 0,
	alert_pending_next_at = NULL, alert_pending_at = NULL, alert_pending_to = NULL`

// iqShowcaseResetAlert starts the alerts of an item over. The outcome of a
// send that is still in progress no longer counts.
const iqShowcaseResetAlert = `consecutive_low = 0, consecutive_invalid = 0, alert_state = 'ok', alert_told = FALSE,
	alert_send_token = '', alert_send_until = NULL, ` + iqShowcaseClearPending

func (r *iqShowcaseRepository) DeleteItem(ctx context.Context, id int64) error {
	res, err := r.db.ExecContext(ctx, `DELETE FROM iq_showcase_items WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return service.ErrIQShowcaseItemNotFound
	}
	return nil
}

// ---- groups and keys ----

func (r *iqShowcaseRepository) GetGroup(ctx context.Context, id int64) (*service.IQShowcaseGroupInfo, error) {
	g := &service.IQShowcaseGroupInfo{}
	err := r.db.QueryRowContext(ctx, `SELECT id, name, platform FROM groups WHERE id = $1 AND deleted_at IS NULL`, id).
		Scan(&g.ID, &g.Name, &g.Platform)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return g, nil
}

func (r *iqShowcaseRepository) GetRunKey(ctx context.Context, id int64) (*service.IQShowcaseRunKey, error) {
	k := &service.IQShowcaseRunKey{}
	var groupID sql.NullInt64
	var expires sql.NullTime
	err := r.db.QueryRowContext(ctx, `
		SELECT k.key, k.group_id, k.status, k.expires_at, k.quota, k.quota_used, COALESCE(u.role, ''), COALESCE(u.status, '')
		FROM api_keys k LEFT JOIN users u ON u.id = k.user_id AND u.deleted_at IS NULL
		WHERE k.id = $1 AND k.deleted_at IS NULL`, id).
		Scan(&k.Key, &groupID, &k.Status, &expires, &k.Quota, &k.QuotaUsed, &k.UserRole, &k.UserStatus)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	k.GroupID, k.ExpiresAt = iqNullInt64(groupID), iqNullTime(expires)
	return k, nil
}

func (r *iqShowcaseRepository) ListKeyOptions(ctx context.Context, groupID int64) ([]*service.IQShowcaseKeyOption, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT k.id, k.name, k.key, k.status, u.email
		FROM api_keys k JOIN users u ON u.id = k.user_id AND u.deleted_at IS NULL AND u.role = $2
		WHERE k.group_id = $1 AND k.deleted_at IS NULL
		ORDER BY k.id`, groupID, service.RoleAdmin)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []*service.IQShowcaseKeyOption{}
	for rows.Next() {
		o := &service.IQShowcaseKeyOption{}
		var raw string
		if err := rows.Scan(&o.ID, &o.Name, &raw, &o.Status, &o.UserEmail); err != nil {
			return nil, err
		}
		o.Masked = maskIQShowcaseKey(raw)
		out = append(out, o)
	}
	return out, rows.Err()
}

func (r *iqShowcaseRepository) WithMonitorKey(ctx context.Context, userID, groupID int64, name string, create func(context.Context) (int64, error)) (int64, error) {
	// A session lock on its own connection: create runs its own transaction on
	// another one. Only one call at a time holds a connection while waiting for
	// a second, so they cannot use up the pool among themselves.
	select {
	case r.keySlot <- struct{}{}:
		defer func() { <-r.keySlot }()
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	conn, err := r.db.Conn(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = conn.Close() }()
	lockKey := fmt.Sprintf("iq_showcase_key:%d:%d", userID, groupID)
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock(hashtextextended($1, 0))`, lockKey); err != nil {
		return 0, err
	}
	defer func() {
		bg, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := conn.ExecContext(bg, `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, lockKey); err != nil {
			// Never hand a connection that may still hold the lock back to the pool.
			_ = conn.Raw(func(any) error { return errBadIQShowcaseConn })
		}
	}()
	var id int64
	err = conn.QueryRowContext(ctx, `
		SELECT k.id FROM api_keys k JOIN users u ON u.id = k.user_id AND u.deleted_at IS NULL
		WHERE k.user_id = $1 AND k.group_id = $2 AND k.name = $3 AND k.deleted_at IS NULL AND k.status = 'active'
		  AND (k.expires_at IS NULL OR k.expires_at > NOW()) AND (k.quota <= 0 OR k.quota_used < k.quota)
		  AND u.role = $4 AND u.status = 'active'
		ORDER BY k.id LIMIT 1`, userID, groupID, name, service.RoleAdmin).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return create(ctx)
	}
	return id, err
}

// ---- prompts ----

func currentIQShowcasePrompt(ctx context.Context, q iqShowcaseQuerier) (*service.IQShowcasePrompt, error) {
	p := &service.IQShowcasePrompt{}
	err := q.QueryRowContext(ctx, `SELECT rev, prompt, created_at FROM iq_showcase_prompts ORDER BY rev DESC LIMIT 1`).
		Scan(&p.Rev, &p.Prompt, &p.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return p, err
}

func (r *iqShowcaseRepository) ListPrompts(ctx context.Context) ([]*service.IQShowcasePrompt, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT rev, prompt, created_at FROM iq_showcase_prompts ORDER BY rev DESC LIMIT 50`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []*service.IQShowcasePrompt{}
	for rows.Next() {
		p := &service.IQShowcasePrompt{}
		if err := rows.Scan(&p.Rev, &p.Prompt, &p.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (r *iqShowcaseRepository) SavePrompt(ctx context.Context, prompt string) (*service.IQShowcasePrompt, error) {
	var out *service.IQShowcasePrompt
	err := r.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, iqShowcasePromptLock); err != nil {
			return err
		}
		cur, err := currentIQShowcasePrompt(ctx, tx)
		if err != nil {
			return err
		}
		if cur != nil && cur.Prompt == prompt {
			out = cur
			return nil
		}
		out = &service.IQShowcasePrompt{Prompt: prompt}
		if err := tx.QueryRowContext(ctx, `INSERT INTO iq_showcase_prompts (prompt) VALUES ($1) RETURNING rev, created_at`, prompt).
			Scan(&out.Rev, &out.CreatedAt); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `
			UPDATE iq_showcase_items SET prompt = $1, prompt_rev = $2, config_rev = config_rev + 1, updated_at = NOW()
			WHERE prompt_rev IS NOT NULL`, prompt, out.Rev)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (r *iqShowcaseRepository) TopModels(ctx context.Context, groupID int64, since time.Time, limit int) ([]*service.IQShowcaseModelUsage, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT m, COUNT(*) FROM (
			SELECT COALESCE(NULLIF(BTRIM(requested_model), ''), model) AS m FROM usage_logs
			WHERE group_id = $1 AND created_at >= $2
			  AND api_key_id NOT IN (SELECT api_key_id FROM iq_showcase_items WHERE api_key_id IS NOT NULL)
		) x WHERE m <> '' GROUP BY m ORDER BY COUNT(*) DESC, m LIMIT $3`, groupID, since, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []*service.IQShowcaseModelUsage{}
	for rows.Next() {
		m := &service.IQShowcaseModelUsage{}
		if err := rows.Scan(&m.Model, &m.Requests); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// ---- cards ----

// pruneIQShowcaseCards keeps, per prompt version and for custom prompts, the
// item's newest max_cards success cards of its current group. Cards drawn
// before an edit of the model stay: the page is a history of what the group
// answered, and each card keeps the model it ran with.
func pruneIQShowcaseCards(ctx context.Context, tx *sql.Tx, itemID int64) error {
	_, err := tx.ExecContext(ctx, iqShowcasePruneCardsSQL+` AND r2.item_id = $2) x
		WHERE r.id = x.id AND `+iqShowcasePruneCardsWhere, iqShowcasePromptRevKeep, itemID)
	return err
}

// iqShowcasePruneCardsSQL ranks success cards per item, those of the item's
// current group apart from stale ones; callers close the subquery and filter.
const iqShowcasePruneCardsSQL = `
	DELETE FROM iq_showcase_results r USING (
		SELECT r2.id, r2.prompt_rev, r2.group_id <> i.group_id AS stale,
		       ROW_NUMBER() OVER (PARTITION BY r2.item_id, r2.group_id = i.group_id, r2.prompt_rev
		                          ORDER BY r2.created_at DESC, r2.id DESC) AS rn,
		       DENSE_RANK() OVER (PARTITION BY r2.item_id, r2.group_id = i.group_id, r2.prompt_rev IS NULL
		                          ORDER BY r2.prompt_rev DESC) AS version_rank,
		       i.max_cards
		FROM iq_showcase_results r2 JOIN iq_showcase_items i ON i.id = r2.item_id
		WHERE r2.success`

const iqShowcasePruneCardsWhere = `(x.stale OR x.rn > x.max_cards OR (x.prompt_rev IS NOT NULL AND x.version_rank > $1))`

const iqShowcaseResultColumns = `r.id, r.item_id, r.config_rev, r.prompt_rev, r.group_id, r.model, r.success, r.error,
	r.http_status, r.latency_ms, r.created_at, r.request_id, r.account_id, r.account_name, r.intent_rule, r.route_state`

func (r *iqShowcaseRepository) ListResults(ctx context.Context, itemID int64, success *bool, limit int) ([]*service.IQShowcaseResult, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT `+iqShowcaseResultColumns+`, r.svg FROM iq_showcase_results r
		WHERE r.item_id = $1 AND ($2::boolean IS NULL OR r.success = $2)
		ORDER BY r.created_at DESC, r.id DESC LIMIT $3`, itemID, success, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []*service.IQShowcaseResult{}
	for rows.Next() {
		res := &service.IQShowcaseResult{}
		var promptRev, account sql.NullInt64
		if err := rows.Scan(&res.ID, &res.ItemID, &res.ConfigRev, &promptRev, &res.GroupID, &res.Model, &res.Success, &res.Error,
			&res.HTTPStatus, &res.LatencyMs, &res.CreatedAt, &res.RequestID, &account, &res.AccountName, &res.IntentRule, &res.RouteState,
			&res.SVG); err != nil {
			return nil, err
		}
		res.PromptRev, res.AccountID = iqNullInt(promptRev), iqNullInt64(account)
		out = append(out, res)
	}
	return out, rows.Err()
}

func (r *iqShowcaseRepository) ListRecentCards(ctx context.Context, limit int) (map[int64][]*service.IQShowcaseAdminCard, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT i.id, c.id, c.model, c.prompt_rev, c.created_at, c.success, c.error, c.account_name, c.intent_rule, c.route_state
		FROM iq_showcase_items i JOIN LATERAL (
			SELECT * FROM iq_showcase_results r WHERE r.item_id = i.id AND r.group_id = i.group_id
			ORDER BY r.created_at DESC, r.id DESC LIMIT $1
		) c ON TRUE
		ORDER BY i.id, c.created_at DESC, c.id DESC`, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[int64][]*service.IQShowcaseAdminCard{}
	for rows.Next() {
		var item int64
		var promptRev sql.NullInt64
		c := &service.IQShowcaseAdminCard{}
		if err := rows.Scan(&item, &c.ID, &c.Model, &promptRev, &c.CreatedAt, &c.Success, &c.Error, &c.AccountName, &c.IntentRule, &c.RouteState); err != nil {
			return nil, err
		}
		c.PromptRev = iqNullInt(promptRev)
		out[item] = append(out[item], c)
	}
	return out, rows.Err()
}

// iqShowcaseAccessSQL is the service.IQShowcaseAccess of group g.
const iqShowcaseAccessSQL = `CASE WHEN g.subscription_type = '` + service.SubscriptionTypeSubscription + `' THEN 'subscription'
	WHEN g.is_exclusive THEN 'granted' ELSE 'all' END`

func (r *iqShowcaseRepository) ListVisibleItems(ctx context.Context) ([]*service.IQShowcaseVisibleItem, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT i.id, i.title, i.model, i.group_id, g.name, `+iqShowcaseAccessSQL+`,
		       i.max_cards, i.logic_enabled, i.svg_enabled,
		       (SELECT r.success FROM iq_showcase_results r
		         WHERE r.item_id = i.id AND r.group_id = i.group_id AND r.config_rev = i.config_rev
		         ORDER BY r.created_at DESC, r.id DESC LIMIT 1)
		FROM iq_showcase_items i JOIN groups g ON g.id = i.group_id AND g.deleted_at IS NULL
		WHERE i.enabled AND i.public
		ORDER BY g.sort_order, g.id, i.sort_order, i.id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []*service.IQShowcaseVisibleItem{}
	for rows.Next() {
		v := &service.IQShowcaseVisibleItem{}
		var last sql.NullBool
		if err := rows.Scan(&v.ID, &v.Title, &v.Model, &v.GroupID, &v.GroupName, &v.Access,
			&v.MaxCards, &v.LogicEnabled, &v.SVGEnabled, &last); err != nil {
			return nil, err
		}
		if last.Valid {
			v.LastDrawing = &last.Bool
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (r *iqShowcaseRepository) ListCardMeta(ctx context.Context, itemID, groupID int64, promptRev, limit int) ([]*service.IQShowcaseCardMeta, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, model, prompt_rev, created_at FROM (
			(SELECT id, model, prompt_rev, created_at FROM iq_showcase_results
			 WHERE item_id = $1 AND group_id = $2 AND success AND prompt_rev = $3
			 ORDER BY created_at DESC, id DESC LIMIT $4)
			UNION ALL
			(SELECT id, model, prompt_rev, created_at FROM iq_showcase_results
			 WHERE item_id = $1 AND group_id = $2 AND success AND prompt_rev IS NULL
			 ORDER BY created_at DESC, id DESC LIMIT $4)
		) c ORDER BY created_at DESC, id DESC`, itemID, groupID, promptRev, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []*service.IQShowcaseCardMeta{}
	for rows.Next() {
		c := &service.IQShowcaseCardMeta{}
		var rev sql.NullInt64
		if err := rows.Scan(&c.ID, &c.Model, &rev, &c.CreatedAt); err != nil {
			return nil, err
		}
		c.PromptRev = iqNullInt(rev)
		out = append(out, c)
	}
	return out, rows.Err()
}

func (r *iqShowcaseRepository) ListCardPromptRevs(ctx context.Context, itemIDs []int64) ([]int, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT DISTINCT r.prompt_rev FROM iq_showcase_results r
		JOIN iq_showcase_items i ON i.id = r.item_id AND i.group_id = r.group_id
		WHERE r.item_id = ANY($1) AND r.success AND r.prompt_rev IS NOT NULL`, pq.Array(itemIDs))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []int{}
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (r *iqShowcaseRepository) GetCardSVGs(ctx context.Context, ids []int64, publicOnly bool) ([]*service.IQShowcaseCardSVG, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT r.id, r.svg, r.group_id, `+iqShowcaseAccessSQL+` FROM iq_showcase_results r
		JOIN iq_showcase_items i ON i.id = r.item_id AND i.group_id = r.group_id
		JOIN groups g ON g.id = i.group_id
		WHERE r.id = ANY($1) AND r.success
		  AND (NOT $2 OR (i.enabled AND i.public AND g.deleted_at IS NULL))`,
		pq.Array(ids), publicOnly)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []*service.IQShowcaseCardSVG{}
	for rows.Next() {
		c := &service.IQShowcaseCardSVG{}
		if err := rows.Scan(&c.ID, &c.SVG, &c.GroupID, &c.Access); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
