package customer

import (
	"context"
	"database/sql"
	"errors"

	"github.com/adriein/soma/app/database"
	"github.com/rotisserie/eris"
)

var ErrCustomerNotFound = eris.New("Customer not found")

type CustomerRepository interface {
	Save(ctx context.Context, customer *Customer) error
	GetByTelegramChatID(ctx context.Context, chatID int64) (*Customer, error)
	GetAll(ctx context.Context) ([]*Customer, error)
}

type SQLiteCustomerRepository struct {
	connection *sql.DB
}

func NewSQLiteCustomerRepository(c *sql.DB) *SQLiteCustomerRepository {
	return &SQLiteCustomerRepository{connection: c}
}

func (r *SQLiteCustomerRepository) Save(ctx context.Context, customer *Customer) error {
	query := `
		INSERT INTO so_users (
			sou_telegram_chat_id,
			sou_name,
			sou_token,
			sou_token_secret,
			sou_token_verifier,
			sou_date_add,
			sou_date_upd
		)
		VALUES (?, ?, ?, ?, ?, datetime('now'), datetime('now'))
		ON CONFLICT (sou_telegram_chat_id)
		DO UPDATE SET
			sou_name           = EXCLUDED.sou_name,
			sou_token          = EXCLUDED.sou_token,
			sou_token_secret   = EXCLUDED.sou_token_secret,
			sou_token_verifier = EXCLUDED.sou_token_verifier,
			sou_date_upd       = datetime('now');
	`

	_, err := r.connection.ExecContext(
		ctx,
		query,
		customer.TelegramChatID,
		customer.Name,
		customer.Token,
		customer.TokenSecret,
		customer.TokenVerifier,
	)
	if err != nil {
		return eris.Wrap(err, "Error saving customer")
	}

	return nil
}

func (r *SQLiteCustomerRepository) GetByTelegramChatID(ctx context.Context, chatID int64) (*Customer, error) {
	query := `
		SELECT
			sou_id,
			sou_name,
			sou_telegram_chat_id,
			sou_token,
			sou_token_secret,
			sou_token_verifier
		FROM so_users
		WHERE sou_telegram_chat_id = ?
	`

	var customer Customer

	if err := r.connection.QueryRowContext(ctx, query, chatID).Scan(
		&customer.ID,
		&customer.Name,
		&customer.TelegramChatID,
		&customer.Token,
		&customer.TokenSecret,
		&customer.TokenVerifier,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, eris.Wrapf(ErrCustomerNotFound, "No customer found with the chat id: %d", chatID)
		}

		return nil, eris.Wrap(err, "Error querying customer by telegram chat id")
	}

	return &customer, nil
}

func (r *SQLiteCustomerRepository) GetAll(ctx context.Context) (customers []*Customer, err error) {
	query := `
		SELECT
			sou_id,
			sou_name,
			sou_telegram_chat_id,
			sou_token,
			sou_token_secret,
			sou_token_verifier
		FROM so_users
		ORDER BY sou_id
	`

	rows, err := r.connection.QueryContext(ctx, query)
	if err != nil {
		return nil, eris.Wrap(err, "Error querying customers")
	}
	defer database.CloseRowsSafely(rows, &err)

	customers = make([]*Customer, 0)
	for rows.Next() {
		var customer Customer
		if err := rows.Scan(
			&customer.ID,
			&customer.Name,
			&customer.TelegramChatID,
			&customer.Token,
			&customer.TokenSecret,
			&customer.TokenVerifier,
		); err != nil {
			return nil, eris.Wrap(err, "Error scanning customer")
		}

		customers = append(customers, &customer)
	}

	if err := rows.Err(); err != nil {
		return nil, eris.Wrap(err, "Error iterating customers")
	}

	return customers, nil
}
