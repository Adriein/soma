package customer

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/adriein/soma/app/pkg/integrations"
	"github.com/adriein/soma/app/pkg/transport"
	"github.com/rotisserie/eris"
)

type CustomerService interface {
	GetCustomer(ctx context.Context, chatID int64) (*Customer, error)
	GetCustomers(ctx context.Context) ([]*Customer, error)
	ConnectNutritionApp(ctx context.Context, chatID int64, customerName string) error
	ExchangeToken(ctx context.Context, chatID int64, tokenVerifier string) error
}

type Service struct {
	nutritionAuth integrations.NutritionAuth
	bot           transport.Bot
	repo          CustomerRepository
}

func NewService(nutritionAuth integrations.NutritionAuth, bot transport.Bot, repo CustomerRepository) *Service {
	return &Service{
		nutritionAuth: nutritionAuth,
		bot:           bot,
		repo:          repo,
	}
}

func (s *Service) GetCustomer(ctx context.Context, chatID int64) (*Customer, error) {
	customer, err := s.repo.GetByTelegramChatID(ctx, chatID)
	if err != nil {
		return nil, eris.Wrap(err, "Error fetching customer")
	}

	return customer, nil
}

func (s *Service) GetCustomers(ctx context.Context) ([]*Customer, error) {
	customer, err := s.repo.GetAll(ctx)
	if err != nil {
		return nil, eris.Wrap(err, "Error fetching customers")
	}

	return customer, nil
}

func (s *Service) ConnectNutritionApp(ctx context.Context, chatID int64, customerName string) error {
	customer, err := s.repo.GetByTelegramChatID(ctx, chatID)

	if customer != nil {
		var markdown strings.Builder

		greetings := fmt.Sprintf("👋 *Hello %s\\!*\n", customer.Name)
		info := "You have already connected *FatSecret*, to proceed just type /assessment\\."

		markdown.WriteString(greetings)
		markdown.WriteString(info)

		payload := transport.TelegramOutgoingMessage{
			ChatID:    chatID,
			Text:      markdown.String(),
			ParseMode: transport.TelegramMarkdownV2,
		}

		if err := s.bot.SendMessage(ctx, payload); err != nil {
			return eris.Wrap(err, "Error sending msg to telegram")
		}

		return nil
	}

	if err != nil && !errors.Is(err, ErrCustomerNotFound) {
		return eris.Wrap(err, "Error getting customer by chat id")
	}

	oauth, err := s.nutritionAuth.GetToken()
	if err != nil {
		return eris.Wrap(err, "Error getting the unauthorized token")
	}

	customer = &Customer{
		Name:           customerName,
		TelegramChatID: chatID,
		Token:          oauth.OAuthToken,
		TokenSecret:    oauth.OAuthTokenSecret,
	}

	authURL, err := s.nutritionAuth.AuthorizeToken(oauth)
	if err != nil {
		return eris.Wrap(err, "Error authorizing the token")
	}

	var markdown strings.Builder

	greetings := fmt.Sprintf("👋 *Hello %s, welcome to Soma\\!*\n\n", customer.Name)
	info := "Let's sync your nutrition data\\! To get started, we just need to connect your *FatSecret* account\\.\n\n"
	instructions := "🔐 Tap the *Authorize* button below to get your secure code\\.\n"
	nextSteps := "Once you have your code, come back here and reply with: `/auth \\<your_code\\>`\\.\n\n"
	footer := "_You will be safely redirected to the official FatSecret authorization page\\._"

	markdown.WriteString(greetings)
	markdown.WriteString(info)
	markdown.WriteString(instructions)
	markdown.WriteString(nextSteps)
	markdown.WriteString(footer)

	payload := transport.TelegramOutgoingMessage{
		ChatID:    chatID,
		Text:      markdown.String(),
		ParseMode: transport.TelegramMarkdownV2,
		ReplyMarkup: &transport.TelegramInlineKeyboardMarkup{
			InlineKeyboard: [][]transport.InlineKeyboardButton{
				{
					{Text: "Authorize", URL: *authURL},
				},
			},
		},
	}

	if err := s.bot.SendMessage(ctx, payload); err != nil {
		return eris.Wrap(err, "Error sending msg to telegram")
	}

	if err := s.repo.Save(ctx, customer); err != nil {
		return eris.Wrap(err, "Error saving the customer")
	}

	return nil
}

func (s *Service) ExchangeToken(ctx context.Context, chatID int64, tokenVerifier string) error {
	customer, err := s.repo.GetByTelegramChatID(ctx, chatID)
	if err != nil {
		return eris.Wrap(err, "Error fetching the customer")
	}

	verifier, err := strconv.Atoi(tokenVerifier)
	if err != nil {
		return eris.Wrap(err, "Error converting verifier into an int")
	}

	payload := &integrations.OAuth{
		OAuthToken:       customer.Token,
		OAuthTokenSecret: customer.TokenSecret,
		OauthVerifyCode:  verifier,
	}

	oauth, err := s.nutritionAuth.VerifyToken(payload)
	if err != nil {
		return eris.Wrap(err, "Error exchanging the token")
	}

	customer.Token = oauth.OAuthToken
	customer.TokenSecret = oauth.OAuthTokenSecret
	customer.TokenVerifier = verifier

	if err := s.repo.Save(ctx, customer); err != nil {
		return eris.Wrap(err, "Error updating the customer")
	}

	return nil
}
