package vendor

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/adriein/soma/app/pkg/constants"
	"github.com/rotisserie/eris"
)

const GeminiURL = "https://generativelanguage.googleapis.com/v1beta/models/gemini-3.5-flash:generateContent"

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
	Properties  map[string]Schema `json:"properties,omitempty"`
	Items       *Schema           `json:"items,omitempty"`
	Required    []string          `json:"required,omitempty"`
}

type GenerationConfig struct {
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

type CalorieAssessment struct {
	EstimatedDailyTargetKcal int      `json:"estimatedDailyTargetKcal"`
	EstimatedIntakeKcal      int      `json:"estimatedIntakeKcal"`
	SufficientForGoals       bool     `json:"sufficientForGoals"`
	AdjustmentExplanation    string   `json:"adjustmentExplanation"`
	FoodsToAddOrRemove       []string `json:"foodsToAddOrRemove"`
}

type MacroAndMuscleReview struct {
	ProteinAndCaloriesSummary string `json:"proteinAndCaloriesSummary"`
	ProteinSynthesisReached   bool   `json:"proteinSynthesisReached"`
	Justification             string `json:"justification"`
}

type MicrobiotaAndLongevityReview struct {
	DistinctPlantsCount      int      `json:"distinctPlantsCount"`
	FibersAndPolyphenols     []string `json:"fibersAndPolyphenols"`
	CircadianAndInflammation string   `json:"circadianAndInflammation"`
}

type ActionItem struct {
	Type           string `json:"type"` // e.g. "remove", "substitute", "add_on"
	Recommendation string `json:"recommendation"`
	Justification  string `json:"justification"`
}

type ExerciseItem struct {
	Name         string `json:"name"`
	Prescription string `json:"prescription"` // sets/reps or work/rest
	Notes        string `json:"notes"`
}

type TrainingRoutine struct {
	Focus     string         `json:"focus"`
	Warmup    string         `json:"warmup"`
	Exercises []ExerciseItem `json:"exercises"`
	Finisher  string         `json:"finisher"`
}

type CoachResponse struct {
	MacrosAndMuscle        MacroAndMuscleReview         `json:"macrosAndMuscle"`
	MicrobiotaAndLongevity MicrobiotaAndLongevityReview `json:"microbiotaAndLongevity"`
	CalorieAssessment      CalorieAssessment            `json:"calorieAssessment"`
	ActionPlan             []ActionItem                 `json:"actionPlan"`
	Routine                *TrainingRoutine             `json:"routine,omitempty"`
	FinalComment           string                       `json:"finalComment"`
}

// --- Client ---

type AI interface {
	Coach(ctx context.Context, systemPrompt, userPrompt string) (*CoachResponse, error)
}

type Gemini struct {
	httpClient *http.Client
}

func NewGemini() *Gemini {
	return &Gemini{
		httpClient: &http.Client{
			Timeout: 60 * time.Second,
		},
	}
}

func coachResponseSchema() *Schema {
	return &Schema{
		Type: "OBJECT",
		Properties: map[string]Schema{
			"macrosAndMuscle": {
				Type: "OBJECT",
				Properties: map[string]Schema{
					"proteinAndCaloriesSummary": {Type: "STRING"},
					"proteinSynthesisReached":   {Type: "BOOLEAN"},
					"justification":             {Type: "STRING"},
				},
				Required: []string{"proteinAndCaloriesSummary", "proteinSynthesisReached", "justification"},
			},
			"microbiotaAndLongevity": {
				Type: "OBJECT",
				Properties: map[string]Schema{
					"distinctPlantsCount":      {Type: "INTEGER"},
					"fibersAndPolyphenols":     {Type: "ARRAY", Items: &Schema{Type: "STRING"}},
					"circadianAndInflammation": {Type: "STRING"},
				},
				Required: []string{"distinctPlantsCount", "fibersAndPolyphenols", "circadianAndInflammation"},
			},
			"calorieAssessment": {
				Type: "OBJECT",
				Properties: map[string]Schema{
					"estimatedDailyTargetKcal": {Type: "INTEGER"},
					"estimatedIntakeKcal":      {Type: "INTEGER"},
					"sufficientForGoals":       {Type: "BOOLEAN"},
					"adjustmentExplanation":    {Type: "STRING"},
					"foodsToAddOrRemove":       {Type: "ARRAY", Items: &Schema{Type: "STRING"}},
				},
				Required: []string{
					"estimatedDailyTargetKcal",
					"estimatedIntakeKcal",
					"sufficientForGoals",
					"adjustmentExplanation",
					"foodsToAddOrRemove",
				},
			},
			"actionPlan": {
				Type: "ARRAY",
				Items: &Schema{
					Type: "OBJECT",
					Properties: map[string]Schema{
						"type":           {Type: "STRING", Description: "remove, substitute, or add_on"},
						"recommendation": {Type: "STRING"},
						"justification":  {Type: "STRING"},
					},
					Required: []string{"type", "recommendation", "justification"},
				},
			},
			"routine": {
				Type:        "OBJECT",
				Description: "Optional workout routine tailored to user preferences when requested or helpful",
				Properties: map[string]Schema{
					"focus":  {Type: "STRING"},
					"warmup": {Type: "STRING"},
					"exercises": {
						Type: "ARRAY",
						Items: &Schema{
							Type: "OBJECT",
							Properties: map[string]Schema{
								"name":         {Type: "STRING"},
								"prescription": {Type: "STRING"},
								"notes":        {Type: "STRING"},
							},
							Required: []string{"name", "prescription", "notes"},
						},
					},
					"finisher": {Type: "STRING"},
				},
				Required: []string{"focus", "warmup", "exercises", "finisher"},
			},
			"finalComment": {Type: "STRING"},
		},
		Required: []string{
			"macrosAndMuscle",
			"microbiotaAndLongevity",
			"calorieAssessment",
			"actionPlan",
			"finalComment",
		},
	}
}

func (g *Gemini) Coach(ctx context.Context, systemPrompt, userPrompt string) (*CoachResponse, error) {
	apiKey := os.Getenv(constants.GeminiApiKey)
	if apiKey == "" {
		return nil, eris.New("Gemini API key is missing")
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
			ResponseMimeType: "application/json",
			ResponseSchema:   coachResponseSchema(),
		},
	}

	jsonData, err := json.Marshal(reqBody)
	if err != nil {
		return nil, eris.Wrap(err, "Gemini coach, error marshaling request json")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, GeminiURL, bytes.NewBuffer(jsonData))
	if err != nil {
		return nil, eris.Wrap(err, "Gemini coach, error creating request")
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-goog-api-key", apiKey)

	resp, err := g.httpClient.Do(req)
	if err != nil {
		return nil, eris.Wrap(err, "Gemini coach, error doing request")
	}
	defer resp.Body.Close()

	resBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, eris.Wrap(err, "Gemini coach, error reading response")
	}

	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusServiceUnavailable {
			return nil, ErrAISpikeDemand
		}
		return nil, eris.Errorf("Gemini response error, %s with http code %d", string(resBody), resp.StatusCode)
	}

	var rawResp GeminiRawResponse
	if err := json.Unmarshal(resBody, &rawResp); err != nil {
		return nil, eris.Wrap(err, "Gemini coach, error unmarshaling wrapper response")
	}

	if len(rawResp.Candidates) == 0 || len(rawResp.Candidates[0].Content.Parts) == 0 {
		return nil, eris.New("Gemini coach, empty candidates in response")
	}

	var coachResp CoachResponse
	if err := json.Unmarshal([]byte(rawResp.Candidates[0].Content.Parts[0].Text), &coachResp); err != nil {
		return nil, eris.Wrap(err, "Gemini coach, error unmarshaling structured JSON output")
	}

	return &coachResp, nil
}
