package coach

import (
	"context"
	"database/sql"
	"errors"

	"github.com/adriein/soma/app/database"
	"github.com/rotisserie/eris"
)

var ErrSessionNotFound = eris.New("Session not found")

type SessionRepository interface {
	Save(ctx context.Context, session *Session) error
	GetActiveByChatID(ctx context.Context, chatID int64) (*Session, error)
	TryTransitionState(ctx context.Context, sessionID int, fromState, toState State) (bool, error)
}

type SQLiteSessionRepository struct {
	connection *sql.DB
}

func NewSQLiteSessionRepository(c *sql.DB) *SQLiteSessionRepository {
	return &SQLiteSessionRepository{connection: c}
}

func (r *SQLiteSessionRepository) Save(ctx context.Context, session *Session) (err error) {
	tx, err := r.connection.BeginTx(ctx, nil)
	if err != nil {
		return eris.Wrap(err, "Error starting transaction to save session")
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	if session.ID == 0 {
		if err = r.insertSession(ctx, tx, session); err != nil {
			return err
		}
	} else {
		if err = r.updateSession(ctx, tx, session); err != nil {
			return err
		}
	}

	if err = r.insertNewTurns(ctx, tx, session); err != nil {
		return err
	}

	if err = tx.Commit(); err != nil {
		return eris.Wrap(err, "Error committing session transaction")
	}

	return nil
}

func (r *SQLiteSessionRepository) insertSession(ctx context.Context, tx *sql.Tx, session *Session) error {
	query := `
		INSERT INTO so_coach_session (
			socs_slug,
			socs_chat_id,
			socs_state,
			socs_eval_days,
			socs_weight_kg,
			socs_date_add,
			socs_date_upd
		)
		VALUES (?, ?, ?, ?, ?, datetime('now'), datetime('now'));
	`

	res, err := tx.ExecContext(
		ctx,
		query,
		session.Slug,
		session.ChatID,
		session.State,
		session.EvalDays,
		session.WeightKg,
	)
	if err != nil {
		return eris.Wrap(err, "Error inserting session")
	}

	id, err := res.LastInsertId()
	if err != nil {
		return eris.Wrap(err, "Error retrieving inserted session id")
	}

	session.ID = int(id)
	return nil
}

func (r *SQLiteSessionRepository) updateSession(ctx context.Context, tx *sql.Tx, session *Session) error {
	query := `
		UPDATE so_coach_session
		SET
			socs_slug      = ?,
			socs_chat_id   = ?,
			socs_state     = ?,
			socs_eval_days = ?,
			socs_weight_kg = ?,
			socs_date_upd  = datetime('now')
		WHERE socs_id = ?;
	`

	res, err := tx.ExecContext(
		ctx,
		query,
		session.Slug,
		session.ChatID,
		session.State,
		session.EvalDays,
		session.WeightKg,
		session.ID,
	)
	if err != nil {
		return eris.Wrap(err, "Error updating session")
	}

	rowsAffected, err := res.RowsAffected()
	if err != nil {
		return eris.Wrap(err, "Error checking updated session rows")
	}
	if rowsAffected == 0 {
		return eris.Wrapf(ErrSessionNotFound, "No session found with id: %d", session.ID)
	}

	return nil
}

func (r *SQLiteSessionRepository) insertNewTurns(ctx context.Context, tx *sql.Tx, session *Session) error {
	query := `
		INSERT INTO so_transcript (
			sot_coach_session_id,
			sot_text,
			sot_role,
			sot_timestamp
		)
		VALUES (?, ?, ?, ?);
	`

	for i := range session.Transcript {
		if session.Transcript[i].ID != 0 {
			continue
		}

		res, err := tx.ExecContext(
			ctx,
			query,
			session.ID,
			session.Transcript[i].Text,
			session.Transcript[i].Role,
			session.Transcript[i].Timestamp,
		)
		if err != nil {
			return eris.Wrap(err, "Error inserting transcript turn")
		}

		turnID, err := res.LastInsertId()
		if err != nil {
			return eris.Wrap(err, "Error retrieving inserted transcript turn id")
		}

		session.Transcript[i].ID = int(turnID)
		session.Transcript[i].AssessmentID = session.ID
	}

	return nil
}

func (r *SQLiteSessionRepository) GetActiveByChatID(ctx context.Context, chatID int64) (session *Session, err error) {
	sessionQuery := `
		SELECT
			socs_id,
			socs_slug,
			socs_chat_id,
			socs_state,
			socs_eval_days,
			socs_weight_kg,
			socs_date_add,
			socs_date_upd
		FROM so_coach_session
		WHERE socs_chat_id = ? AND socs_state NOT IN (?, ?)
		ORDER BY socs_date_add DESC, socs_id DESC
		LIMIT 1;
	`

	var s Session
	if err := r.connection.QueryRowContext(ctx, sessionQuery, chatID, StateCompleted, StateCancelled).Scan(
		&s.ID,
		&s.Slug,
		&s.ChatID,
		&s.State,
		&s.EvalDays,
		&s.WeightKg,
		&s.CreatedAt,
		&s.UpdatedAt,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, eris.Wrapf(ErrSessionNotFound, "No active session found with chat id: %d", chatID)
		}

		return nil, eris.Wrap(err, "Error querying active session by chat id")
	}

	transcriptQuery := `
		SELECT
			sot_id,
			sot_coach_session_id,
			sot_text,
			sot_role,
			sot_timestamp
		FROM so_transcript
		WHERE sot_coach_session_id = ?
		ORDER BY sot_timestamp ASC, sot_id ASC;
	`

	rows, err := r.connection.QueryContext(ctx, transcriptQuery, s.ID)
	if err != nil {
		return nil, eris.Wrap(err, "Error querying session transcript")
	}
	defer database.CloseRowsSafely(rows, &err)

	for rows.Next() {
		var turn Turn
		var text sql.NullString

		if scanErr := rows.Scan(
			&turn.ID,
			&turn.AssessmentID,
			&text,
			&turn.Role,
			&turn.Timestamp,
		); scanErr != nil {
			return nil, eris.Wrap(scanErr, "Error scanning transcript turn")
		}

		if text.Valid {
			turn.Text = text.String
		}

		s.Transcript = append(s.Transcript, turn)
	}

	return &s, nil
}

func (r *SQLiteSessionRepository) TryTransitionState(ctx context.Context, sessionID int, fromState, toState State) (bool, error) {
	query := `
		UPDATE so_coach_session
		SET
			socs_state    = ?,
			socs_date_upd = datetime('now')
		WHERE socs_id = ? AND socs_state = ?;
	`

	res, err := r.connection.ExecContext(ctx, query, toState, sessionID, fromState)
	if err != nil {
		return false, eris.Wrap(err, "Error transitioning session state")
	}

	rowsAffected, err := res.RowsAffected()
	if err != nil {
		return false, eris.Wrap(err, "Error checking transitioned session rows")
	}

	return rowsAffected == 1, nil
}
