// Package transport
package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/adriein/soma/app/pkg/constants"
	"github.com/rotisserie/eris"
)

const (
	TelegramAPIURL               = "https://api.telegram.org"
	TelegramAPIGetUpdatesMethod         = "getUpdates"
	TelegramAPISendMessageMethod        = "sendMessage"
	TelegramAPIAnswerCallbackQueryMethod = "answerCallbackQuery"
	TelegramMarkdownV2                  = "MarkdownV2"
	TelegramMaxMessageCharLength = 4000
)

type TelegramUser struct {
	ID        int    `json:"id"`
	FirstName string `json:"first_name"`
	Username  string `json:"username"`
}

type TelegramChat struct {
	ID   int64  `json:"id"`
	Type string `json:"type"`
}

type TelegramIncomingMessage struct {
	ID       int          `json:"message_id"`
	ThreadID int          `json:"message_thread_id"`
	From     TelegramUser `json:"from"`
	Chat     TelegramChat `json:"chat"`
	Text     string       `json:"text"`
	Date     int          `json:"date"`
}

type TelegramCallbackQuery struct {
	ID      string                  `json:"id"`
	From    TelegramUser            `json:"from"`
	Message TelegramIncomingMessage `json:"message"`
	Data    string                  `json:"data"`
}

type TelegramUpdate struct {
	ID            int                     `json:"update_id"`
	Message       TelegramIncomingMessage `json:"message"`
	CallbackQuery *TelegramCallbackQuery  `json:"callback_query,omitempty"`
	Err           error                   `json:"-"`
}

type getUpdatesPayload struct {
	Offset  int `json:"offset,omitempty"`
	Timeout int `json:"timeout,omitempty"`
}

type getUpdatesRes struct {
	Ok     bool             `json:"ok"`
	Result []TelegramUpdate `json:"result"`
}

type TelegramInlineKeyboardMarkup struct {
	InlineKeyboard [][]InlineKeyboardButton `json:"inline_keyboard"`
}

type InlineKeyboardButton struct {
	Text         string `json:"text"`
	URL          string `json:"url,omitempty"`
	CallbackData string `json:"callback_data,omitempty"`
}

type TelegramOutgoingMessage struct {
	ChatID      int64                         `json:"chat_id"`
	Text        string                        `json:"text"`
	ParseMode   string                        `json:"parse_mode"`
	ReplyMarkup *TelegramInlineKeyboardMarkup `json:"reply_markup,omitempty"`
}

type TelegramAnswerCallbackQuery struct {
	CallbackQueryID string `json:"callback_query_id"`
	Text            string `json:"text,omitempty"`
}

type Bot interface {
	Poll(ctx context.Context, ch chan<- TelegramUpdate)
	SendMessage(ctx context.Context, payload TelegramOutgoingMessage) error
	AnswerCallbackQuery(ctx context.Context, callbackQueryID string, text string) error
}

type TelegramBot struct {
	url string
}

func NewTelegramBot() *TelegramBot {
	token := os.Getenv(constants.TelegramBotApiToken)
	url := fmt.Sprintf("%s/bot%s", TelegramAPIURL, token)

	return &TelegramBot{
		url: url,
	}
}

func (b *TelegramBot) notify(ctx context.Context, ch chan<- TelegramUpdate, update TelegramUpdate) {
	select {
	case ch <- update:
	case <-ctx.Done():
	}
}

func (b *TelegramBot) Poll(ctx context.Context, ch chan<- TelegramUpdate) {
	messageOffset := 0

	for {
		if ctx.Err() != nil {
			return
		}

		payload := getUpdatesPayload{
			Timeout: 30,
			Offset:  messageOffset,
		}

		body, err := json.Marshal(payload)
		if err != nil {
			b.notify(ctx, ch, TelegramUpdate{Err: eris.Wrap(err, "Failed encoding payload")})
			time.Sleep(time.Second * 2)
			continue
		}

		url := fmt.Sprintf("%s/%s", b.url, TelegramAPIGetUpdatesMethod)

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			b.notify(ctx, ch, TelegramUpdate{Err: eris.Wrap(err, "Failed creating the request")})
			time.Sleep(time.Second * 2)
			return
		}

		req.Header.Set("Content-Type", "application/json")

		res, err := http.DefaultClient.Do(req)
		if err != nil {
			b.notify(ctx, ch, TelegramUpdate{Err: eris.Wrap(err, "Failed doing the request")})
			time.Sleep(time.Second * 2)
			return
		}

		if res.StatusCode != http.StatusOK {
			b.notify(ctx, ch, TelegramUpdate{Err: eris.Errorf("Error with status code %d", res.StatusCode)})
			res.Body.Close()
			time.Sleep(time.Second * 2)
			return
		}

		var response getUpdatesRes
		err = json.NewDecoder(res.Body).Decode(&response)
		res.Body.Close()

		if err != nil {
			b.notify(ctx, ch, TelegramUpdate{Err: eris.Wrap(err, "Error decoding json")})
			res.Body.Close()
			time.Sleep(time.Second * 2)
			return
		}

		for _, update := range response.Result {
			b.notify(ctx, ch, update)
			messageOffset = update.ID + 1
		}
	}
}

func (b *TelegramBot) SendMessage(ctx context.Context, payload TelegramOutgoingMessage) error {
	return b.postJSON(ctx, TelegramAPISendMessageMethod, payload)
}

func (b *TelegramBot) AnswerCallbackQuery(ctx context.Context, callbackQueryID string, text string) error {
	return b.postJSON(ctx, TelegramAPIAnswerCallbackQueryMethod, TelegramAnswerCallbackQuery{
		CallbackQueryID: callbackQueryID,
		Text:            text,
	})
}

func (b *TelegramBot) postJSON(ctx context.Context, method string, payload any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return eris.Wrap(err, "Error marshalling payload")
	}

	url := fmt.Sprintf("%s/%s", b.url, method)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return eris.Wrap(err, "Error creating the request")
	}

	req.Header.Set("Content-Type", "application/json")

	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return eris.Wrap(err, "Error doing the request")
	}

	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		bodyBytes, readErr := io.ReadAll(res.Body)

		if readErr != nil {
			return eris.Errorf("HTTP %d: failed to read error response body: %v", res.StatusCode, readErr)
		}

		serverErrorMsg := string(bodyBytes)

		return eris.Errorf("HTTP %d: %s", res.StatusCode, serverErrorMsg)
	}

	return nil
}
