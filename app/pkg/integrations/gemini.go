// Package integrations
package integrations

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/adriein/soma/app/pkg/constants"
	"github.com/rotisserie/eris"
)

const GeminiURL = "https://generativelanguage.googleapis.com/v1beta/models/%s:generateContent"

var geminiModels = []string{
	"gemini-3.5-flash-lite",
	"gemini-3.5-flash",
	"gemini-3.6-flash",
	"gemini-3.8-flash",
	"gemini-3.1-flash-lite",
}

var ErrAISpikeDemand = eris.New("Model currently experiencing high demand")

// --- Request Types ---

type Part struct {
	Text string `json:"text"`
}

type Content struct {
	Role  string `json:"role,omitempty"`
	Parts []Part `json:"parts"`
}

type Schema struct {
	Type        string            `json:"type,omitempty"`
	Description string            `json:"description,omitempty"`
	Enum        []string          `json:"enum,omitempty"`
	Properties  map[string]Schema `json:"properties,omitempty"`
	Items       *Schema           `json:"items,omitempty"`
	Required    []string          `json:"required,omitempty"`
}

type GenerationConfig struct {
	Temperature      float64 `json:"temperature,omitempty"`
	ResponseMimeType string  `json:"responseMimeType,omitempty"`
	ResponseSchema   *Schema `json:"responseSchema,omitempty"`
}

type GeminiRequest struct {
	SystemInstruction *Content          `json:"systemInstruction,omitempty"`
	Contents          []Content         `json:"contents"`
	GenerationConfig  *GenerationConfig `json:"generationConfig,omitempty"`
}

// --- Response Types ---

type Candidate struct {
	Content Content `json:"content"`
}

type GeminiRawResponse struct {
	Candidates []Candidate `json:"candidates"`
}

type AgentReport struct {
	Summary      string   `json:"summary"`
	Observations []string `json:"observations"`
	Alerts       []string `json:"alerts"`
	Actions      []string `json:"actions"`
}

type SavedMealMatch struct {
	Matched     bool   `json:"matched"`
	SavedMealID string `json:"saved_meal_id"`
	Reason      string `json:"reason"`
}

// --- Client ---

type AI interface {
	Ask(ctx context.Context, systemPrompt, userPrompt string) (*AgentReport, error)
	MatchSavedMeal(ctx context.Context, systemPrompt, userPrompt string) (*SavedMealMatch, error)
}

type Gemini struct {
	httpClient *http.Client
	logger     *slog.Logger
}

func NewGemini(logger *slog.Logger) *Gemini {
	return &Gemini{
		httpClient: &http.Client{
			Timeout: 120 * time.Second,
		},
		logger: logger,
	}
}

func agentReportSchema() *Schema {
	return &Schema{
		Type: "OBJECT",
		Properties: map[string]Schema{
			"summary": {
				Type:        "STRING",
				Description: "Concise 2-3 sentence overall summary of the analyzed period.",
			},
			"observations": {
				Type:        "ARRAY",
				Description: "Up to 4 concrete, data-backed observations.",
				Items:       &Schema{Type: "STRING"},
			},
			"alerts": {
				Type:        "ARRAY",
				Description: "Key gaps, missing data, safety concerns, or restriction violations (empty if none).",
				Items:       &Schema{Type: "STRING"},
			},
			"actions": {
				Type:        "ARRAY",
				Description: "Up to 3 prioritized, concrete next-step recommendations.",
				Items:       &Schema{Type: "STRING"},
			},
		},
		Required: []string{
			"summary",
			"observations",
			"alerts",
			"actions",
		},
	}
}

func savedMealMatchSchema() *Schema {
	return &Schema{
		Type: "OBJECT",
		Properties: map[string]Schema{
			"matched": {
				Type:        "BOOLEAN",
				Description: "True only if one of the provided Saved Meals clearly matches the user's description.",
			},
			"saved_meal_id": {
				Type:        "STRING",
				Description: "The exact ID of the matched Saved Meal, or empty string if matched is false.",
			},
			"reason": {
				Type:        "STRING",
				Description: "Brief explanation of why the meal matched or why no meal matched.",
			},
		},
		Required: []string{
			"matched",
			"saved_meal_id",
			"reason",
		},
	}
}

func (g *Gemini) Ask(ctx context.Context, systemPrompt, userPrompt string) (*AgentReport, error) {
	var report AgentReport
	if err := g.generateStructured(ctx, systemPrompt, userPrompt, agentReportSchema(), &report); err != nil {
		return nil, err
	}

	return &report, nil
}

func (g *Gemini) MatchSavedMeal(ctx context.Context, systemPrompt, userPrompt string) (*SavedMealMatch, error) {
	var match SavedMealMatch
	if err := g.generateStructured(ctx, systemPrompt, userPrompt, savedMealMatchSchema(), &match); err != nil {
		return nil, err
	}

	return &match, nil
}

func (g *Gemini) generateStructured(ctx context.Context, systemPrompt, userPrompt string, schema *Schema, out any) error {
	apiKey := os.Getenv(constants.GeminiApiKey)

	if apiKey == "" {
		return eris.New("Gemini API key is missing")
	}

	reqBody := GeminiRequest{
		SystemInstruction: &Content{
			Parts: []Part{{Text: systemPrompt}},
		},
		Contents: []Content{
			{
				Role:  "user",
				Parts: []Part{{Text: userPrompt}},
			},
		},
		GenerationConfig: &GenerationConfig{
			Temperature:      0.3,
			ResponseMimeType: "application/json",
			ResponseSchema:   schema,
		},
	}

	jsonData, err := json.Marshal(reqBody)
	if err != nil {
		return eris.Wrap(err, "Gemini error marshaling request json")
	}

	var (
		resBody   []byte
		succeeded bool
	)

	for _, model := range geminiModels {
		g.logger.Debug("Trying Gemini model", "model", model)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf(GeminiURL, model), bytes.NewReader(jsonData))
		if err != nil {
			return eris.Wrap(err, "Gemini error creating request")
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-goog-api-key", apiKey)

		resp, err := g.httpClient.Do(req)
		if err != nil {
			return eris.Wrap(err, "Gemini error doing request")
		}
		resBody, err = io.ReadAll(resp.Body)

		if closeErr := resp.Body.Close(); closeErr != nil && err == nil {
			err = eris.Wrap(closeErr, "Gemini error closing response body")
		}

		if err != nil {
			return eris.Wrap(err, "Gemini error reading response")
		}

		if resp.StatusCode != http.StatusOK {
			if resp.StatusCode == http.StatusServiceUnavailable {
				g.logger.Debug("Model unavaliable", "model", model, "response", string(resBody))
				continue
			}

			return eris.Errorf("Gemini response error, %s with http code %d", string(resBody), resp.StatusCode)
		}

		succeeded = true

		break
	}

	if !succeeded {
		return ErrAISpikeDemand
	}

	var rawResp GeminiRawResponse
	if err := json.Unmarshal(resBody, &rawResp); err != nil {
		return eris.Wrap(err, "Gemini error unmarshaling wrapper response")
	}

	if len(rawResp.Candidates) == 0 || len(rawResp.Candidates[0].Content.Parts) == 0 {
		return eris.New("Gemini empty candidates in response")
	}

	if err := json.Unmarshal([]byte(rawResp.Candidates[0].Content.Parts[0].Text), out); err != nil {
		return eris.Wrap(err, "Gemini error unmarshaling structured JSON output")
	}

	return nil
}
