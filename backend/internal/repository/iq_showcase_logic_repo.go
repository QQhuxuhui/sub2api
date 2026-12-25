package repository

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

// errBadIQShowcaseConn makes database/sql discard the connection.
var errBadIQShowcaseConn = driver.ErrBadConn

// iqShowcaseSetJoin resolves the set an item uses; NULL is the built-in one.
const iqShowcaseSetJoin = `JOIN iq_probe_question_sets s
	ON s.id = COALESCE(i.logic_set_id, (SELECT b.id FROM iq_probe_question_sets b WHERE b.builtin))`

// ---- running ----

func (r *iqShowcaseRepository) ListDue(ctx context.Context, limit int) ([]service.IQShowcaseDue, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT item_id, kind FROM (
			SELECT DISTINCT ON (d.group_id) d.* FROM (
				SELECT id AS item_id, group_id, 'svg' AS kind, next_run_at AS due_at FROM iq_showcase_items
				WHERE enabled AND svg_enabled AND next_run_at <= NOW()
				UNION ALL
				SELECT id, group_id, 'logic', logic_next_run_at FROM iq_showcase_items
				WHERE enabled AND logic_enabled AND logic_next_run_at <= NOW()
			) d
			WHERE NOT EXISTS (SELECT 1 FROM iq_showcase_group_leases l WHERE l.group_id = d.group_id AND l.lease_until > NOW())
			ORDER BY d.group_id, d.due_at, d.item_id, d.kind
		) x ORDER BY due_at, item_id LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []service.IQShowcaseDue{}
	for rows.Next() {
		var d service.IQShowcaseDue
		if err := rows.Scan(&d.ItemID, &d.Check); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (r *iqShowcaseRepository) ClaimItem(ctx context.Context, id int64, check, token string, lease time.Duration, due bool) (*service.IQShowcaseItem, error) {
	var claimed *service.IQShowcaseItem
	err := r.inTx(ctx, func(tx *sql.Tx) error {
		claimed = nil
		it, err := lockIQShowcaseItem(ctx, tx, id)
		if errors.Is(err, service.ErrIQShowcaseItemNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if due {
			var ready bool
			if err := tx.QueryRowContext(ctx, `
				SELECT enabled AND CASE WHEN $2 = 'logic' THEN logic_enabled AND logic_next_run_at <= NOW()
				                        ELSE svg_enabled AND next_run_at <= NOW() END
				FROM iq_showcase_items WHERE id = $1`, id, check).Scan(&ready); err != nil {
				return err
			}
			if !ready {
				return nil
			}
		}
		res, err := tx.ExecContext(ctx, `
			INSERT INTO iq_showcase_group_leases AS l (group_id, item_id, check_kind, token, lease_until)
			VALUES ($1, $2, $3, $4, NOW() + make_interval(secs => $5))
			ON CONFLICT (group_id) DO UPDATE SET item_id = EXCLUDED.item_id, check_kind = EXCLUDED.check_kind,
				token = EXCLUDED.token, lease_until = EXCLUDED.lease_until
			WHERE l.lease_until < NOW()`, it.GroupID, id, check, token, lease.Seconds())
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil
		}
		if due {
			query := `UPDATE iq_showcase_items SET next_run_at = NOW() + make_interval(mins => interval_minutes) WHERE id = $1 RETURNING next_run_at`
			dest := &it.NextRunAt
			if check == service.IQShowcaseCheckLogic {
				query = `UPDATE iq_showcase_items SET logic_next_run_at = NOW() + make_interval(mins => logic_interval_minutes) WHERE id = $1 RETURNING logic_next_run_at`
				dest = &it.LogicNextRunAt
			}
			if err := tx.QueryRowContext(ctx, query, id).Scan(dest); err != nil {
				return err
			}
		}
		claimed = it
		return nil
	})
	if err != nil {
		return nil, err
	}
	return claimed, nil
}

func (r *iqShowcaseRepository) RenewLease(ctx context.Context, l service.IQShowcaseLease, lease time.Duration) (bool, error) {
	res, err := r.db.ExecContext(ctx, `
		UPDATE iq_showcase_group_leases SET lease_until = NOW() + make_interval(secs => $4)
		WHERE group_id = $1 AND token = $2 AND lease_until > NOW()
		  AND EXISTS (SELECT 1 FROM iq_showcase_items WHERE id = $3)`, l.GroupID, l.Token, l.ItemID, lease.Seconds())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (r *iqShowcaseRepository) ReleaseLease(ctx context.Context, l service.IQShowcaseLease) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM iq_showcase_group_leases WHERE group_id = $1 AND token = $2`, l.GroupID, l.Token)
	return err
}

// finish runs write while the item and the lease are locked, then releases
// the lease. write is skipped when either is gone.
func (r *iqShowcaseRepository) finish(ctx context.Context, l service.IQShowcaseLease, write func(tx *sql.Tx, item *service.IQShowcaseItem) error) (bool, error) {
	owned := false
	err := r.inTx(ctx, func(tx *sql.Tx) error {
		owned = false
		item, err := lockIQShowcaseItem(ctx, tx, l.ItemID)
		if err != nil && !errors.Is(err, service.ErrIQShowcaseItemNotFound) {
			return err
		}
		if item != nil {
			// The set comes before the lease in the lock order.
			if _, err := lockIQShowcaseSetRevision(ctx, tx, item.LogicSetID); err != nil {
				return err
			}
			var one int
			err = tx.QueryRowContext(ctx, `
				SELECT 1 FROM iq_showcase_group_leases WHERE group_id = $1 AND token = $2 AND lease_until > NOW() FOR UPDATE`,
				l.GroupID, l.Token).Scan(&one)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			if err := write(tx, item); err != nil {
				return err
			}
			owned = true
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM iq_showcase_group_leases WHERE group_id = $1 AND token = $2`, l.GroupID, l.Token)
		return err
	})
	return owned && err == nil, err
}

// lockIQShowcaseSetRevision returns the revision of a set (0 = built-in) and
// keeps its questions from changing until the transaction ends. A missing set
// has revision 0.
func lockIQShowcaseSetRevision(ctx context.Context, tx *sql.Tx, setID int64) (int, error) {
	var rev int
	err := tx.QueryRowContext(ctx, `
		SELECT revision FROM iq_probe_question_sets WHERE CASE WHEN $1::bigint = 0 THEN builtin ELSE id = $1 END FOR SHARE`, setID).Scan(&rev)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return rev, err
}

func (r *iqShowcaseRepository) CompleteRound(ctx context.Context, l service.IQShowcaseLease, res *service.IQShowcaseResult) (bool, error) {
	return r.finish(ctx, l, func(tx *sql.Tx, _ *service.IQShowcaseItem) error {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO iq_showcase_results (item_id, config_rev, prompt_rev, group_id, api_key_id, model, success, svg, error,
				http_status, latency_ms, requested_at, request_id, route_state)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)`,
			l.ItemID, res.ConfigRev, res.PromptRev, res.GroupID, res.APIKeyID, res.Model, res.Success, res.SVG, res.Error,
			res.HTTPStatus, res.LatencyMs, res.RequestedAt, res.RequestID, res.RouteState); err != nil {
			return err
		}
		if err := pruneIQShowcaseCards(ctx, tx, l.ItemID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `
			DELETE FROM iq_showcase_results WHERE item_id = $1 AND NOT success AND id NOT IN (
				SELECT id FROM iq_showcase_results WHERE item_id = $1 AND NOT success
				ORDER BY created_at DESC, id DESC LIMIT $2)`, l.ItemID, iqShowcaseFailureKeep)
		return err
	})
}

func (r *iqShowcaseRepository) CompleteLogicRound(ctx context.Context, l service.IQShowcaseLease, run *service.IQShowcaseRun, answers []*service.IQShowcaseAnswer, advance func(*service.IQShowcaseItem) *service.IQShowcaseAlertUpdate) (bool, error) {
	return r.finish(ctx, l, func(tx *sql.Tx, item *service.IQShowcaseItem) error {
		if err := tx.QueryRowContext(ctx, `
			INSERT INTO iq_showcase_runs (item_id, group_id, api_key_id, protocol, model, reasoning_effort, max_output_tokens,
				set_id, set_name, set_revision, logic_rev, trigger, status, score, total_count, correct_count, wrong_count,
				format_error_count, error_count, earned_weight, total_weight, input_tokens, output_tokens, message, started_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25)
			RETURNING id`,
			l.ItemID, run.GroupID, run.APIKeyID, run.Protocol, run.Model, run.ReasoningEffort, run.MaxOutputTokens,
			run.SetID, run.SetName, run.SetRevision, run.LogicRev, run.Trigger, run.Status, run.Score, run.TotalCount, run.CorrectCount,
			run.WrongCount, run.FormatErrorCount, run.ErrorCount, run.EarnedWeight, run.TotalWeight, run.InputTokens, run.OutputTokens,
			run.Message, run.StartedAt).Scan(&run.ID); err != nil {
			return err
		}
		for _, a := range answers {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO iq_showcase_answers (run_id, question_id, question_title, expected_answer, judge_type, weight, verdict,
					extracted_answer, response_text, error_message, http_status, response_model, input_tokens, output_tokens,
					reasoning_tokens, latency_ms, first_token_ms, requested_at, request_id, route_state)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20)`,
				run.ID, a.QuestionID, a.QuestionTitle, a.ExpectedAnswer, a.JudgeType, a.Weight, a.Verdict,
				a.ExtractedAnswer, a.ResponseText, a.ErrorMessage, a.HTTPStatus, a.ResponseModel, a.InputTokens, a.OutputTokens,
				a.ReasoningTokens, a.LatencyMs, a.FirstTokenMs, a.RequestedAt, a.RequestID, a.RouteState); err != nil {
				return err
			}
		}
		setRev, err := lockIQShowcaseSetRevision(ctx, tx, item.LogicSetID)
		if err != nil {
			return err
		}
		if item.LogicRev != run.LogicRev || setRev != run.SetRevision || item.AlertRev != run.AlertRev {
			return nil
		}
		return writeIQShowcaseAlert(ctx, tx, item.ID, advance(item))
	})
}

func writeIQShowcaseAlert(ctx context.Context, tx *sql.Tx, itemID int64, u *service.IQShowcaseAlertUpdate) error {
	if u == nil {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE iq_showcase_items SET alert_told = alert_told AND logic_state_ver = $2,
			alert_send_token = CASE WHEN logic_state_ver = $2 THEN alert_send_token ELSE '' END,
			alert_send_until = CASE WHEN logic_state_ver = $2 THEN alert_send_until END,
			logic_state_ver = $2, consecutive_low = $3, consecutive_invalid = $4, alert_state = $5
		WHERE id = $1`, itemID, u.StateVer, u.ConsecutiveLow, u.ConsecutiveInvalid, u.State); err != nil {
		return err
	}
	if u.Kind == "" && !u.ClearPending {
		return nil
	}
	if u.Kind == "" {
		_, err := tx.ExecContext(ctx, `UPDATE iq_showcase_items SET `+iqShowcaseClearPending+` WHERE id = $1`, itemID)
		return err
	}
	_, err := tx.ExecContext(ctx, `
		UPDATE iq_showcase_items SET alert_pending_kind = $2, alert_pending_body = $3, alert_pending_attempts = 0,
			alert_pending_next_at = NOW(), alert_pending_at = clock_timestamp(), alert_pending_to = NULL
		WHERE id = $1`, itemID, u.Kind, u.Body)
	return err
}

// ---- questions and rounds ----

func (r *iqShowcaseRepository) GetLogicSet(ctx context.Context, setID int64) (*service.IQShowcaseLogicSet, error) {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	set := &service.IQShowcaseLogicSet{}
	err = tx.QueryRowContext(ctx, `
		SELECT id, name, revision FROM iq_probe_question_sets WHERE CASE WHEN $1::bigint = 0 THEN builtin ELSE id = $1 END`, setID).
		Scan(&set.ID, &set.Name, &set.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrIQProbeSetNotFound
	}
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+iqProbeQuestionColumns+` FROM iq_probe_questions
		WHERE set_id = $1 AND enabled ORDER BY sort_order, id`, set.ID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		q, err := scanIQProbeQuestion(rows)
		if err != nil {
			return nil, err
		}
		set.Questions = append(set.Questions, q)
	}
	return set, rows.Err()
}

func (r *iqShowcaseRepository) ListLogicSnapshots(ctx context.Context, ids []int64) (map[int64]*service.IQShowcaseLogicSnapshot, error) {
	return listIQShowcaseSnapshots(ctx, r.db, ids)
}

func listIQShowcaseSnapshots(ctx context.Context, q iqShowcaseQuerier, ids []int64) (map[int64]*service.IQShowcaseLogicSnapshot, error) {
	var filter any
	if ids != nil {
		filter = pq.Array(ids)
	}
	out := map[int64]*service.IQShowcaseLogicSnapshot{}
	rows, err := q.QueryContext(ctx, `
		SELECT i.id, s.id, s.name, s.revision, (SELECT COUNT(*) FROM iq_probe_questions q WHERE q.set_id = s.id AND q.enabled),
		       lr.id, lr.started_at, COALESCE(lr.status, ''), COALESCE(lr.message, '')
		FROM iq_showcase_items i `+iqShowcaseSetJoin+`
		LEFT JOIN LATERAL (
			SELECT r.id, r.started_at, r.status, r.message FROM iq_showcase_runs r
			WHERE r.item_id = i.id AND r.logic_rev = i.logic_rev AND r.set_id = s.id AND r.set_revision = s.revision
			ORDER BY r.started_at DESC, r.id DESC LIMIT 1
		) lr ON TRUE
		WHERE $1::bigint[] IS NULL OR i.id = ANY($1)`, filter)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id int64
		var runID sql.NullInt64
		var at sql.NullTime
		s := &service.IQShowcaseLogicSnapshot{Trend: []service.IQShowcaseTrendPoint{}}
		if err := rows.Scan(&id, &s.SetID, &s.SetName, &s.SetRevision, &s.QuestionCount, &runID, &at, &s.LastStatus, &s.LastMessage); err != nil {
			_ = rows.Close()
			return nil, err
		}
		s.LastRunID, s.LastRunAt = runID.Int64, iqNullTime(at)
		out[id] = s
	}
	if err := closeIQRows(rows); err != nil {
		return nil, err
	}
	// Newest first: the trend takes scored and invalid rounds, the scores only
	// scored ones, each with its own limit.
	rows, err = q.QueryContext(ctx, `
		SELECT i.id, x.kind, x.started_at, x.score
		FROM iq_showcase_items i `+iqShowcaseSetJoin+`
		JOIN LATERAL (
			(SELECT 'trend' AS kind, r.id, r.started_at, r.score FROM iq_showcase_runs r
			 WHERE r.item_id = i.id AND r.logic_rev = i.logic_rev AND r.set_id = s.id AND r.set_revision = s.revision AND r.status IN ('scored', 'invalid')
			 ORDER BY r.started_at DESC, r.id DESC LIMIT $2)
			UNION ALL
			(SELECT 'score', r.id, r.started_at, r.score FROM iq_showcase_runs r
			 WHERE r.item_id = i.id AND r.logic_rev = i.logic_rev AND r.set_id = s.id AND r.set_revision = s.revision AND r.status = 'scored'
			 ORDER BY r.started_at DESC, r.id DESC LIMIT $3)
		) x ON TRUE
		WHERE $1::bigint[] IS NULL OR i.id = ANY($1)
		ORDER BY i.id, x.kind, x.started_at DESC, x.id DESC`, filter, service.IQShowcaseTrendRounds, service.IQShowcaseSuggestMaxRounds)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id int64
		var kind string
		var at time.Time
		var score sql.NullFloat64
		if err := rows.Scan(&id, &kind, &at, &score); err != nil {
			_ = rows.Close()
			return nil, err
		}
		s := out[id]
		if s == nil {
			continue
		}
		if kind == "score" {
			if s.LastScoreAt == nil {
				t := at
				s.LastScoreAt = &t
			}
			s.Scores = append(s.Scores, score.Float64)
			continue
		}
		p := service.IQShowcaseTrendPoint{At: at}
		if score.Valid {
			v := score.Float64
			p.Score = &v
		}
		s.Trend = append(s.Trend, p)
	}
	if err := closeIQRows(rows); err != nil {
		return nil, err
	}
	for _, s := range out {
		for i, j := 0, len(s.Trend)-1; i < j; i, j = i+1, j-1 {
			s.Trend[i], s.Trend[j] = s.Trend[j], s.Trend[i]
		}
	}
	return out, nil
}

func closeIQRows(rows *sql.Rows) error {
	err := rows.Err()
	if cerr := rows.Close(); err == nil {
		err = cerr
	}
	return err
}

func (r *iqShowcaseRepository) AdoptThreshold(ctx context.Context, id int64, decide func(*service.IQShowcaseItem, int, []float64) (float64, error)) (*service.IQShowcaseItem, error) {
	err := r.inTx(ctx, func(tx *sql.Tx) error {
		item, err := lockIQShowcaseItem(ctx, tx, id)
		if err != nil {
			return err
		}
		setRev, err := lockIQShowcaseSetRevision(ctx, tx, item.LogicSetID)
		if err != nil {
			return err
		}
		snaps, err := listIQShowcaseSnapshots(ctx, tx, []int64{id})
		if err != nil {
			return err
		}
		var scores []float64
		if s := snaps[id]; s != nil {
			scores = s.Scores
		}
		threshold, err := decide(item, setRev, scores)
		if err != nil {
			return err
		}
		next := *item
		next.AlertLowEnabled, next.AlertThreshold = true, threshold
		return writeIQShowcaseItem(ctx, tx, item, &next)
	})
	if err != nil {
		return nil, err
	}
	return r.GetItem(ctx, id)
}

func (r *iqShowcaseRepository) ListRuns(ctx context.Context, f service.IQShowcaseRunFilter) ([]*service.IQShowcaseRun, int64, error) {
	const where = ` WHERE ($1::bigint = 0 OR r.item_id = $1) AND ($2 = '' OR r.status = $2)`
	var total int64
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM iq_showcase_runs r`+where, f.ItemID, f.Status).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT r.id, r.item_id, r.group_id, r.protocol, r.model, r.reasoning_effort, r.max_output_tokens, r.set_id, r.set_name,
		       r.set_revision, r.logic_rev, r.trigger, r.status, r.score, r.total_count, r.correct_count, r.wrong_count,
		       r.format_error_count, r.error_count, r.earned_weight, r.total_weight, r.input_tokens, r.output_tokens, r.message,
		       COALESCE(r.routes::text, ''), r.started_at, r.finished_at, i.title, COALESCE(g.name, '')
		FROM iq_showcase_runs r JOIN iq_showcase_items i ON i.id = r.item_id LEFT JOIN groups g ON g.id = r.group_id`+where+`
		ORDER BY r.started_at DESC, r.id DESC LIMIT $3 OFFSET $4`, f.ItemID, f.Status, f.PageSize, (f.Page-1)*f.PageSize)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	out := []*service.IQShowcaseRun{}
	for rows.Next() {
		run := &service.IQShowcaseRun{}
		var score sql.NullFloat64
		var routes string
		if err := rows.Scan(&run.ID, &run.ItemID, &run.GroupID, &run.Protocol, &run.Model, &run.ReasoningEffort, &run.MaxOutputTokens,
			&run.SetID, &run.SetName, &run.SetRevision, &run.LogicRev, &run.Trigger, &run.Status, &score, &run.TotalCount,
			&run.CorrectCount, &run.WrongCount, &run.FormatErrorCount, &run.ErrorCount, &run.EarnedWeight, &run.TotalWeight,
			&run.InputTokens, &run.OutputTokens, &run.Message, &routes, &run.StartedAt, &run.FinishedAt, &run.ItemTitle, &run.GroupName); err != nil {
			return nil, 0, err
		}
		if score.Valid {
			run.Score = &score.Float64
		}
		if routes != "" {
			if err := json.Unmarshal([]byte(routes), &run.Routes); err != nil {
				return nil, 0, err
			}
		}
		out = append(out, run)
	}
	return out, total, rows.Err()
}

func (r *iqShowcaseRepository) ListAnswers(ctx context.Context, runID int64) ([]*service.IQShowcaseAnswer, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, run_id, question_id, question_title, expected_answer, judge_type, weight, verdict, extracted_answer, response_text,
		       error_message, http_status, response_model, input_tokens, output_tokens, reasoning_tokens, latency_ms, first_token_ms,
		       requested_at, request_id, account_id, account_name, intent_rule, route_state, created_at
		FROM iq_showcase_answers WHERE run_id = $1 ORDER BY id`, runID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []*service.IQShowcaseAnswer{}
	for rows.Next() {
		a := &service.IQShowcaseAnswer{}
		var at sql.NullTime
		var account sql.NullInt64
		if err := rows.Scan(&a.ID, &a.RunID, &a.QuestionID, &a.QuestionTitle, &a.ExpectedAnswer, &a.JudgeType, &a.Weight, &a.Verdict,
			&a.ExtractedAnswer, &a.ResponseText, &a.ErrorMessage, &a.HTTPStatus, &a.ResponseModel, &a.InputTokens, &a.OutputTokens,
			&a.ReasoningTokens, &a.LatencyMs, &a.FirstTokenMs, &at, &a.RequestID, &account, &a.AccountName, &a.IntentRule, &a.RouteState,
			&a.CreatedAt); err != nil {
			return nil, err
		}
		a.RequestedAt, a.AccountID = iqNullTime(at), iqNullInt64(account)
		out = append(out, a)
	}
	return out, rows.Err()
}

// ---- routes ----

// iqShowcaseRoutesSQL sums up the answers of run r as []IQShowcaseRouteSummary.
const iqShowcaseRoutesSQL = `COALESCE((
	SELECT jsonb_agg(jsonb_build_object('account_id', x.account_id, 'account_name', x.account_name, 'rule', x.intent_rule,
	                                    'state', x.route_state, 'count', x.n) ORDER BY x.n DESC, x.account_name, x.intent_rule)
	FROM (SELECT account_id, account_name, intent_rule, route_state, COUNT(*) AS n FROM iq_showcase_answers
	      WHERE run_id = r.id AND route_state <> '' GROUP BY 1, 2, 3, 4) x), '[]'::jsonb)`

// RunRoutes prefers the stored summary, which outlives the answers. Until it
// is written, the answers say what is known so far.
func (r *iqShowcaseRepository) RunRoutes(ctx context.Context, runIDs []int64) (map[int64][]*service.IQShowcaseRouteSummary, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT r.id, COALESCE(r.routes, `+iqShowcaseRoutesSQL+`)::text FROM iq_showcase_runs r WHERE r.id = ANY($1)`, pq.Array(runIDs))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[int64][]*service.IQShowcaseRouteSummary{}
	for rows.Next() {
		var run int64
		var raw string
		if err := rows.Scan(&run, &raw); err != nil {
			return nil, err
		}
		var routes []*service.IQShowcaseRouteSummary
		if err := json.Unmarshal([]byte(raw), &routes); err != nil {
			return nil, err
		}
		out[run] = routes
	}
	return out, rows.Err()
}

// iqShowcaseResolveSQL looks a pending request up in the usage log and the
// intent hits. Usage is written before the hit batch at times, so a request
// without a rule is looked at again until it is two minutes old. The window
// around requested_at keeps the hit lookup on its (group, time) index: an
// answer is stored when its round ends, up to an hour after the request.
const iqShowcaseResolveSet = `
	account_id = u.account_id,
	account_name = COALESCE((SELECT acc.name FROM accounts acc WHERE acc.id = u.account_id), ''),
	intent_rule = h.rule,
	route_state = CASE WHEN h.rule <> '' OR t.created_at < NOW() - INTERVAL '2 minutes' THEN 'resolved' ELSE 'pending' END`

const iqShowcaseRuleLookup = `LEFT JOIN LATERAL (
		SELECT COALESCE((SELECT h.rule_name FROM intent_route_hits h
			WHERE h.group_id = p.group_id AND h.created_at BETWEEN p.requested_at - INTERVAL '1 minute' AND p.requested_at + INTERVAL '10 minutes'
			  AND h.request_id = p.request_id AND h.api_key_id = p.api_key_id AND h.rule_name <> ''
			ORDER BY h.id LIMIT 1), '') AS rule
	) h ON TRUE`

func (r *iqShowcaseRepository) ResolveRoutes(ctx context.Context) error {
	for _, q := range []string{
		`UPDATE iq_showcase_answers t SET ` + iqShowcaseResolveSet + `
		 FROM (SELECT a.id, a.request_id, a.requested_at, r.group_id, r.api_key_id
		       FROM iq_showcase_answers a JOIN iq_showcase_runs r ON r.id = a.run_id
		       WHERE a.route_state = 'pending' AND a.created_at < NOW() - INTERVAL '15 seconds') p
		 JOIN usage_logs u ON u.request_id = p.request_id AND u.api_key_id = p.api_key_id ` + iqShowcaseRuleLookup + `
		 WHERE t.id = p.id`,
		`UPDATE iq_showcase_results t SET ` + iqShowcaseResolveSet + `
		 FROM (SELECT id, request_id, requested_at, group_id, api_key_id FROM iq_showcase_results
		       WHERE route_state = 'pending' AND created_at < NOW() - INTERVAL '15 seconds') p
		 JOIN usage_logs u ON u.request_id = p.request_id AND u.api_key_id = p.api_key_id ` + iqShowcaseRuleLookup + `
		 WHERE t.id = p.id`,
		`UPDATE iq_showcase_answers SET route_state = 'unknown' WHERE route_state = 'pending' AND created_at < NOW() - INTERVAL '1 hour'`,
		`UPDATE iq_showcase_results SET route_state = 'unknown' WHERE route_state = 'pending' AND created_at < NOW() - INTERVAL '1 hour'`,
		`UPDATE iq_showcase_runs r SET routes = ` + iqShowcaseRoutesSQL + `
		 WHERE r.routes IS NULL
		   AND NOT EXISTS (SELECT 1 FROM iq_showcase_answers a WHERE a.run_id = r.id AND a.route_state = 'pending')`,
	} {
		if _, err := r.db.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	return nil
}

// ---- alerts ----

// iqShowcaseAlertCurrent holds while an item is watched and still measures
// what its alert state was counted on; the version is service.IQShowcaseMeasureVer.
const iqShowcaseAlertCurrent = `i.enabled AND i.logic_enabled AND EXISTS (SELECT 1 FROM iq_probe_question_sets s
	WHERE CASE WHEN i.logic_set_id IS NULL THEN s.builtin ELSE s.id = i.logic_set_id END
	  AND i.logic_state_ver = CONCAT(i.logic_rev, ':', s.id, ':', s.revision))`

// NextAlert first drops the mails about questions that have changed since: an
// edited set raises its revision without touching the items.
func (r *iqShowcaseRepository) NextAlert(ctx context.Context, token string, lease time.Duration) (*service.IQShowcasePendingAlert, error) {
	if _, err := r.db.ExecContext(ctx, `UPDATE iq_showcase_items i SET `+iqShowcaseClearPending+`
		WHERE i.alert_pending_kind <> '' AND NOT (`+iqShowcaseAlertCurrent+`)`); err != nil {
		return nil, err
	}
	var next *service.IQShowcasePendingAlert
	err := r.inTx(ctx, func(tx *sql.Tx) error {
		next = nil
		a := &service.IQShowcasePendingAlert{Token: token}
		err := tx.QueryRowContext(ctx, `
			SELECT i.id, i.alert_pending_kind, i.alert_pending_body, i.alert_pending_to, i.alert_pending_attempts, i.alert_pending_at,
				i.alert_told, i.alert_pending_at <= clock_timestamp() - INTERVAL '24 hours'
			FROM iq_showcase_items i
			WHERE i.alert_pending_kind <> '' AND i.alert_pending_next_at <= NOW()
			  AND (i.alert_send_until IS NULL OR i.alert_send_until <= NOW()) AND `+iqShowcaseAlertCurrent+`
			ORDER BY i.alert_pending_next_at, i.id LIMIT 1
			FOR UPDATE OF i SKIP LOCKED`).
			Scan(&a.ItemID, &a.Kind, &a.Body, pq.Array(&a.To), &a.Attempts, &a.QueuedAt, &a.WasTold, &a.Expired)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		next = a
		if a.Expired {
			_, err = tx.ExecContext(ctx, `UPDATE iq_showcase_items SET `+iqShowcaseClearPending+` WHERE id = $1`, a.ItemID)
			return err
		}
		a.Attempts++
		_, err = tx.ExecContext(ctx, `
			UPDATE iq_showcase_items SET alert_send_token = $2, alert_send_until = NOW() + make_interval(secs => $3),
				alert_told = alert_told OR $4, alert_pending_attempts = alert_pending_attempts + 1,
				alert_pending_next_at = NOW() + CASE alert_pending_attempts
					WHEN 0 THEN INTERVAL '1 minute' WHEN 1 THEN INTERVAL '5 minutes' WHEN 2 THEN INTERVAL '15 minutes'
					ELSE INTERVAL '1 hour' END
			WHERE id = $1`, a.ItemID, token, lease.Seconds(), a.Kind != service.IQProbeAlertOK)
		return err
	})
	if err != nil {
		return nil, err
	}
	return next, nil
}

func (r *iqShowcaseRepository) SettleAlert(ctx context.Context, a *service.IQShowcasePendingAlert, delivered bool, left []string) error {
	done, problem := delivered && len(left) == 0, a.Kind != service.IQProbeAlertOK
	return r.inTx(ctx, func(tx *sql.Tx) error {
		// told: delivered problem = yes, delivered recovery = no, failed = as before.
		told := a.WasTold
		if problem && delivered {
			told = true
		} else if !problem && done {
			told = false
		}
		res, err := tx.ExecContext(ctx, `UPDATE iq_showcase_items SET alert_send_token = '', alert_send_until = NULL, alert_told = $3
			WHERE id = $1 AND alert_send_token = $2`, a.ItemID, a.Token, told)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil
		}
		switch {
		case done:
			_, err = tx.ExecContext(ctx, `UPDATE iq_showcase_items SET `+iqShowcaseClearPending+`
				WHERE id = $1 AND alert_pending_at = $2`, a.ItemID, a.QueuedAt)
		case delivered:
			_, err = tx.ExecContext(ctx, `UPDATE iq_showcase_items SET alert_pending_to = $3
				WHERE id = $1 AND alert_pending_at = $2`, a.ItemID, a.QueuedAt, pq.Array(left))
		case !told:
			// Recovered meanwhile from a problem nobody heard of: say neither.
			_, err = tx.ExecContext(ctx, `UPDATE iq_showcase_items SET `+iqShowcaseClearPending+`
				WHERE id = $1 AND alert_pending_kind = $2`, a.ItemID, service.IQProbeAlertOK)
		}
		return err
	})
}

// ---- seed and maintenance ----

func (r *iqShowcaseRepository) Seed(ctx context.Context, set *service.IQProbeQuestionSet, questions []*service.IQProbeQuestion, prompt string) error {
	return r.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, iqShowcasePromptLock); err != nil {
			return err
		}
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM iq_probe_question_sets WHERE builtin)`).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			var id int64
			if err := tx.QueryRowContext(ctx, `INSERT INTO iq_probe_question_sets (name, description, builtin) VALUES ($1, $2, TRUE) RETURNING id`,
				set.Name, set.Description).Scan(&id); err != nil {
				return err
			}
			for _, q := range questions {
				q.SetID = id
				if _, err := insertIQProbeQuestion(ctx, tx, q); err != nil {
					return err
				}
			}
		}
		for _, stmt := range []struct {
			sql  string
			args []any
		}{
			{`INSERT INTO iq_showcase_prompts (prompt) SELECT $1::text WHERE NOT EXISTS (SELECT 1 FROM iq_showcase_prompts)`, []any{prompt}},
			// An older image edits prompt without knowing prompt_rev.
			{`UPDATE iq_showcase_items i SET prompt_rev = NULL FROM iq_showcase_prompts p WHERE p.rev = i.prompt_rev AND p.prompt <> i.prompt`, nil},
			// It also edits questions and items without raising the revisions, so
			// compare them with the latest round that claims the current ones.
			{`UPDATE iq_probe_question_sets s SET revision = revision + 1
			  WHERE EXISTS (SELECT 1 FROM (
				SELECT r.started_at, r.total_count FROM iq_showcase_runs r
				WHERE r.set_id = s.id AND r.set_revision = s.revision AND r.status <> 'skipped'
				ORDER BY r.started_at DESC, r.id DESC LIMIT 1) last
			  WHERE last.total_count <> (SELECT COUNT(*) FROM iq_probe_questions q WHERE q.set_id = s.id AND q.enabled)
			     OR EXISTS (SELECT 1 FROM iq_probe_questions q WHERE q.set_id = s.id AND q.updated_at > last.started_at))`, nil},
			{`UPDATE iq_showcase_items i SET logic_rev = i.logic_rev + 1, ` + iqShowcaseResetAlert + `
			  FROM (SELECT DISTINCT ON (r.item_id) r.* FROM iq_showcase_runs r ORDER BY r.item_id, r.started_at DESC, r.id DESC) last
			  WHERE last.item_id = i.id AND last.logic_rev = i.logic_rev
			    AND (last.group_id, last.api_key_id, last.protocol, last.model, last.reasoning_effort, last.max_output_tokens)
			        IS DISTINCT FROM (i.group_id, i.api_key_id, i.protocol, i.model, i.reasoning_effort, i.max_output_tokens)`, nil},
		} {
			if _, err := tx.ExecContext(ctx, stmt.sql, stmt.args...); err != nil {
				return err
			}
		}
		return nil
	})
}

func (r *iqShowcaseRepository) Maintenance(ctx context.Context, failRetention, answerRetention, runRetention time.Duration) error {
	for _, stmt := range []struct {
		sql string
		arg any
	}{
		{`DELETE FROM iq_showcase_results WHERE NOT success AND created_at < NOW() - make_interval(secs => $1)`, failRetention.Seconds()},
		{`DELETE FROM iq_showcase_answers a USING iq_showcase_runs r
		  WHERE r.id = a.run_id AND r.routes IS NOT NULL AND a.created_at < NOW() - make_interval(secs => $1)`, answerRetention.Seconds()},
		{`DELETE FROM iq_showcase_runs WHERE started_at < NOW() - make_interval(secs => $1)`, runRetention.Seconds()},
		{iqShowcasePruneCardsSQL + `) x WHERE r.id = x.id AND ` + iqShowcasePruneCardsWhere, iqShowcasePromptRevKeep},
	} {
		if _, err := r.db.ExecContext(ctx, stmt.sql, stmt.arg); err != nil {
			return err
		}
	}
	return nil
}
