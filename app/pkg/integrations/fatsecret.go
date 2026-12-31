package integrations

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/adriein/soma/app/internal/nutrition"
	"github.com/adriein/soma/app/pkg/constants"
	"github.com/adriein/soma/app/pkg/helper/clock"
	"github.com/rotisserie/eris"
)

const (
	GetRequestTokenURL               = "https://authentication.fatsecret.com/oauth/request_token"
	AuthorizeTokenURL                = "https://authentication.fatsecret.com/oauth/authorize"
	GetAccessTokenURL                = "https://authentication.fatsecret.com/oauth/access_token"
	OAuthSignatureMethod             = "HMAC-SHA1"
	OAuthVersion                     = "1.0"
	FSGetTokenResOAuthTokenKey       = "oauth_token"
	FSGetTokenResOAuthTokenSecretKey = "oauth_token_secret"
)

type NutritionAuth interface {
	GetToken() (*OAuth, error)
	AuthorizeToken(oauth *OAuth) (*string, error)
	VerifyToken(oauth *OAuth) (*OAuth, error)
}

type OAuth struct {
	OAuthToken       string
	OAuthTokenSecret string
	OauthVerifyCode  int
}

type DiaryMeal struct {
	ID                 string `json:"food_entry_id"`
	Calcium            string `json:"calcium"`
	Calories           string `json:"calories"`
	Carbohydrate       string `json:"carbohydrate"`
	Cholesterol        string `json:"cholesterol"`
	DateInt            string `json:"date_int"`
	Fat                string `json:"fat"`
	Fiber              string `json:"fiber"`
	Description        string `json:"food_entry_description"`
	Name               string `json:"food_entry_name"`
	FoodID             string `json:"food_id"`
	Iron               string `json:"iron"`
	Meal               string `json:"meal"`
	MonounsaturatedFat string `json:"monounsaturated_fat"`
	NumberOfUnits      string `json:"number_of_units"`
	PolyunsaturatedFat string `json:"polyunsaturated_fat"`
	Potassium          string `json:"potassium"`
	Protein            string `json:"protein"`
	SaturatedFat       string `json:"saturated_fat"`
	ServingID          string `json:"serving_id"`
	Sodium             string `json:"sodium"`
	Sugar              string `json:"sugar"`
	VitaminA           string `json:"vitamin_a"`
	VitaminC           string `json:"vitamin_c"`
}

type FsDiaryEntry struct {
	Entries struct {
		Meals []DiaryMeal `json:"food_entry"`
	} `json:"food_entries"`
}

type FatSecretList[T any] []T

func (l *FatSecretList[T]) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil
	}

	if trimmed[0] == '[' {
		var items []T
		if err := json.Unmarshal(trimmed, &items); err != nil {
			return err
		}
		*l = items
		return nil
	}

	var item T
	if err := json.Unmarshal(trimmed, &item); err != nil {
		return err
	}
	*l = []T{item}
	return nil
}

type SavedMeal struct {
	ID          string `json:"saved_meal_id"`
	Name        string `json:"saved_meal_name"`
	Description string `json:"saved_meal_description"`
	Meals       string `json:"meals"`
}

type FsSavedMealsResponse struct {
	SavedMeals struct {
		Meals FatSecretList[SavedMeal] `json:"saved_meal"`
	} `json:"saved_meals"`
}

type SavedMealItem struct {
	ID            string `json:"saved_meal_item"`
	FoodID        string `json:"food_id"`
	Name          string `json:"saved_meal_item_name"`
	ServingID     string `json:"serving_id"`
	NumberOfUnits string `json:"number_of_units"`
}

type FsSavedMealItemsResponse struct {
	SavedMealItems struct {
		Items FatSecretList[SavedMealItem] `json:"saved_meal_item"`
	} `json:"saved_meal_items"`
}

type FatSecret struct{}

func NewFatSecret() *FatSecret {
	return &FatSecret{}
}

func (fs *FatSecret) makeRequestAuth(method string, requestURL string, extraParams map[string]string, tokenSecret string) ([]byte, error) {
	params := fs.mergeWithBasicParams(extraParams)

	keys := make([]string, 0, len(params))

	for k := range params {
		keys = append(keys, k)
	}

	sort.Strings(keys)

	paramPairs := make([]string, 0, len(keys))

	for _, k := range keys {
		paramPairs = append(paramPairs, fmt.Sprintf("%s=%s", fs.oauthEscape(k), fs.oauthEscape(params[k])))
	}

	normalizedParams := strings.Join(paramPairs, "&")

	signatureBaseString := fmt.Sprintf("%s&%s&%s",
		method,
		fs.oauthEscape(requestURL),
		fs.oauthEscape(normalizedParams),
	)

	signingKey := fs.buildSigningKey(tokenSecret)

	mac := hmac.New(sha1.New, []byte(signingKey))
	mac.Write([]byte(signatureBaseString))
	signature := base64.StdEncoding.EncodeToString(mac.Sum(nil))

	params["oauth_signature"] = signature

	form := url.Values{}

	for k, v := range params {
		form.Add(k, v)
	}

	req, err := fs.buildRequest(method, requestURL, form)
	if err != nil {
		return nil, eris.Wrap(err, "Failed to build the request")
	}

	client := &http.Client{}

	resp, err := client.Do(req)
	if err != nil {
		return nil, eris.Wrap(err, "Failed to execute HTTP request")
	}

	defer func() {
		if err := resp.Body.Close(); err != nil {
			slog.Warn("failed to close response body", "err", err)
		}
	}()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, eris.Wrap(err, "Failed to read response body")
	}

	return body, nil
}

func (fs *FatSecret) GetToken() (*OAuth, error) {
	params := map[string]string{
		"oauth_callback": "oob",
	}

	body, err := fs.makeRequestAuth(http.MethodGet, GetRequestTokenURL, params, "")
	if err != nil {
		return nil, err
	}

	values, err := url.ParseQuery(string(body))
	if err != nil {
		return nil, eris.Wrap(err, "Failed to parse query string")
	}

	oauthToken := values.Get(FSGetTokenResOAuthTokenKey)
	oauthTokenSecret := values.Get(FSGetTokenResOAuthTokenSecretKey)

	return &OAuth{
		OAuthToken:       oauthToken,
		OAuthTokenSecret: oauthTokenSecret,
	}, nil
}

func (fs *FatSecret) AuthorizeToken(oauth *OAuth) (*string, error) {
	url := fmt.Sprintf("%s?oauth_token=%s", AuthorizeTokenURL, oauth.OAuthToken)

	return &url, nil
}

func (fs *FatSecret) VerifyToken(oauth *OAuth) (*OAuth, error) {
	params := map[string]string{
		"oauth_token":    oauth.OAuthToken,
		"oauth_verifier": strconv.Itoa(oauth.OauthVerifyCode),
	}

	body, err := fs.makeRequestAuth(http.MethodGet, GetAccessTokenURL, params, oauth.OAuthTokenSecret)
	if err != nil {
		return nil, err
	}

	values, err := url.ParseQuery(string(body))
	if err != nil {
		return nil, eris.Wrap(err, "Failed to parse query string")
	}

	oauthToken := values.Get(FSGetTokenResOAuthTokenKey)
	oauthTokenSecret := values.Get(FSGetTokenResOAuthTokenSecretKey)

	return &OAuth{
		OAuthToken:       oauthToken,
		OAuthTokenSecret: oauthTokenSecret,
		OauthVerifyCode:  oauth.OauthVerifyCode,
	}, nil
}

func (fs *FatSecret) GetDiaryMeals(ctx context.Context, creds nutrition.Credentials, from time.Time) ([]*nutrition.Meal, error) {
	oauth := &OAuth{
		OAuthToken:       creds.Token,
		OAuthTokenSecret: creds.Secret,
		OauthVerifyCode:  creds.Verifier,
	}

	result, err := fs.GetDiaryEntries(oauth, from)
	if err != nil {
		return nil, err
	}

	meals := make([]*nutrition.Meal, len(result.Entries.Meals))
	for idx, fsMeal := range result.Entries.Meals {
		meals[idx] = toNutritionMeal(&fsMeal)
	}

	return meals, nil
}

func (fs *FatSecret) CopyMealFromDate(ctx context.Context, creds nutrition.Credentials, date time.Time) error {
	unixTimestamp := date.Unix()

	const secondsInDay = 24 * 60 * 60
	targetDateInDaysSince1970 := unixTimestamp / secondsInDay

	nowInUnixTimestamp := clock.Now().Unix()
	destinationDateInDaysSince1970 := nowInUnixTimestamp / secondsInDay

	oauth := &OAuth{
		OAuthToken:       creds.Token,
		OAuthTokenSecret: creds.Secret,
	}

	params := map[string]string{
		"oauth_token": oauth.OAuthToken,
		"from_date":   strconv.FormatInt(targetDateInDaysSince1970, 10),
		"to_date":     strconv.FormatInt(destinationDateInDaysSince1970, 10),
		"format":      "json",
	}

	_, err := fs.makeRequestAuth(http.MethodPost, "https://platform.fatsecret.com/rest/food-entries/copy/v1", params, oauth.OAuthTokenSecret)
	if err != nil {
		return eris.Wrap(err, "Error makeing the request")
	}

	return nil
}

func (fs *FatSecret) GetSavedMeals(ctx context.Context, creds nutrition.Credentials) ([]*nutrition.Meal, error) {
	params := map[string]string{
		"oauth_token": creds.Token,
		"format":      "json",
	}

	body, err := fs.makeRequestAuth(http.MethodGet, "https://platform.fatsecret.com/rest/saved-meals/v1", params, creds.Secret)
	if err != nil {
		return nil, eris.Wrap(err, "Error making the request")
	}

	var res FsSavedMealsResponse
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, eris.Wrap(err, "Failed to parse response body into JSON")
	}

	meals := make([]*nutrition.Meal, len(res.SavedMeals.Meals))
	for idx, sm := range res.SavedMeals.Meals {
		meals[idx] = &nutrition.Meal{
			ID:          sm.ID,
			Name:        sm.Name,
			Description: sm.Description,
			Meal:        nutrition.MealType(sm.Meals),
		}
	}

	return meals, nil
}

func (fs *FatSecret) GetFoodInSavedMeal(ctx context.Context, creds nutrition.Credentials, mealID int) ([]*nutrition.Meal, error) {
	params := map[string]string{
		"oauth_token":   creds.Token,
		"saved_meal_id": strconv.Itoa(mealID),
		"format":        "json",
	}

	body, err := fs.makeRequestAuth(http.MethodGet, "https://platform.fatsecret.com/rest/saved-meals/item/v2", params, creds.Secret)
	if err != nil {
		return nil, eris.Wrap(err, "Error making the request")
	}

	var res FsSavedMealItemsResponse
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, eris.Wrap(err, "Failed to parse response body into JSON")
	}

	meals := make([]*nutrition.Meal, len(res.SavedMealItems.Items))
	for idx, item := range res.SavedMealItems.Items {
		meals[idx] = &nutrition.Meal{
			ID:            item.ID,
			FoodID:        item.FoodID,
			Name:          item.Name,
			ServingID:     item.ServingID,
			NumberOfUnits: item.NumberOfUnits,
		}
	}

	return meals, nil
}

func (fs *FatSecret) RegisterSavedMeal(ctx context.Context, creds nutrition.Credentials, foods []*nutrition.Meal, date time.Time) error {
	if len(foods) == 0 {
		return eris.New("No foods provided to register saved meal")
	}

	const secondsInDay = 24 * 60 * 60
	daysSince1970 := date.Unix() / secondsInDay

	for _, food := range foods {
		params := map[string]string{
			"oauth_token":     creds.Token,
			"food_id":         food.FoodID,
			"food_entry_name": food.Name,
			"serving_id":      food.ServingID,
			"number_of_units": food.NumberOfUnits,
			"meal":            strings.ToLower(string(food.Meal)),
			"date":            strconv.FormatInt(daysSince1970, 10),
			"format":          "json",
		}

		body, err := fs.makeRequestAuth(
			http.MethodPost,
			"https://platform.fatsecret.com/rest/food-entries/v1",
			params,
			creds.Secret,
		)
		if err != nil {
			return eris.Wrapf(err, "Error creating food entry for %q", food.Name)
		}

		var apiErr struct {
			Error *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(body, &apiErr); err == nil && apiErr.Error != nil {
			return eris.Errorf("FatSecret error creating food entry for %q (code %d): %s", food.Name, apiErr.Error.Code, apiErr.Error.Message)
		}
	}

	return nil
}

func toNutritionMeal(fsMeal *DiaryMeal) *nutrition.Meal {
	return &nutrition.Meal{
		ID:                 fsMeal.ID,
		Calcium:            fsMeal.Calcium,
		Calories:           fsMeal.Calories,
		Carbohydrate:       fsMeal.Carbohydrate,
		Cholesterol:        fsMeal.Cholesterol,
		DateInt:            fsMeal.DateInt,
		Fat:                fsMeal.Fat,
		Fiber:              fsMeal.Fiber,
		Description:        fsMeal.Description,
		Name:               fsMeal.Name,
		FoodID:             fsMeal.FoodID,
		Iron:               fsMeal.Iron,
		Meal:               nutrition.MealType(fsMeal.Meal),
		MonounsaturatedFat: fsMeal.MonounsaturatedFat,
		NumberOfUnits:      fsMeal.NumberOfUnits,
		PolyunsaturatedFat: fsMeal.PolyunsaturatedFat,
		Potassium:          fsMeal.Potassium,
		Protein:            fsMeal.Protein,
		SaturatedFat:       fsMeal.SaturatedFat,
		ServingID:          fsMeal.ServingID,
		Sodium:             fsMeal.Sodium,
		Sugar:              fsMeal.Sugar,
		VitaminA:           fsMeal.VitaminA,
		VitaminC:           fsMeal.VitaminC,
	}
}

func (fs *FatSecret) GetDiaryEntries(oauth *OAuth, from time.Time) (*FsDiaryEntry, error) {
	unixTimestamp := from.Unix()

	const secondsInDay = 24 * 60 * 60
	daysSince1970 := unixTimestamp / secondsInDay

	params := map[string]string{
		"oauth_token": oauth.OAuthToken,
		"date":        strconv.FormatInt(daysSince1970, 10),
		"format":      "json",
	}

	body, err := fs.makeRequestAuth(http.MethodGet, "https://platform.fatsecret.com/rest/food-entries/v2", params, oauth.OAuthTokenSecret)
	if err != nil {
		return nil, eris.Wrap(err, "Error makeing the request")
	}

	var diaryEntry FsDiaryEntry
	err = json.Unmarshal(body, &diaryEntry)
	if err != nil {
		return nil, eris.Wrap(err, "Failed to parse response body into JSON")
	}

	return &diaryEntry, nil
}

func (fs *FatSecret) generateNonce() string {
	const charset = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

	result := make([]byte, 11)
	for i := range result {
		num, err := rand.Int(rand.Reader, big.NewInt(int64(len(charset))))
		if err != nil {
			return ""
		}
		result[i] = charset[num.Int64()]
	}

	return string(result)
}

func (fs *FatSecret) oauthEscape(s string) string {
	escaped := url.QueryEscape(s)

	return strings.ReplaceAll(escaped, "+", "%20")
}

func (fs *FatSecret) mergeWithBasicParams(params map[string]string) map[string]string {
	clientID := os.Getenv(constants.FatSecretClientId)

	baseParams := map[string]string{
		"oauth_consumer_key":     clientID,
		"oauth_signature_method": OAuthSignatureMethod,
		"oauth_timestamp":        strconv.FormatInt(time.Now().Unix(), 10),
		"oauth_nonce":            fs.generateNonce(),
		"oauth_version":          OAuthVersion,
	}

	maps.Copy(baseParams, params)

	return baseParams
}

func (fs *FatSecret) buildSigningKey(tokenSecret string) string {
	consumerSecret := os.Getenv(constants.FatSecretApiKeyOauth1)

	if tokenSecret != "" {
		return fmt.Sprintf("%s&%s", fs.oauthEscape(consumerSecret), fs.oauthEscape(tokenSecret))
	}

	return fmt.Sprintf("%s&", fs.oauthEscape(consumerSecret))
}

func (fs *FatSecret) buildRequest(method string, requestURL string, form url.Values) (*http.Request, error) {
	if method == http.MethodGet {
		req, err := http.NewRequest(http.MethodGet, requestURL+"?"+form.Encode(), nil)
		if err != nil {
			return nil, eris.Wrap(err, "Failed to create HTTP request")
		}

		return req, nil
	}

	req, err := http.NewRequest(http.MethodPost, requestURL, strings.NewReader(form.Encode()))

	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	if err != nil {
		return nil, eris.Wrap(err, "Failed to create HTTP request")
	}

	return req, nil
}
