package integrations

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
				Type:        "OBJECT",
				Description: "Evaluation of protein intake, calories, and muscle protein synthesis.",
				Properties: map[string]Schema{
					"proteinAndCaloriesSummary": {Type: "STRING", Description: "Brief summary of total protein and calorie intake relative to muscle hypertrophy goals."},
					"proteinSynthesisReached":   {Type: "BOOLEAN", Description: "True if daily protein intake reaches the threshold for muscle protein synthesis (~1.6-2.2g/kg)."},
					"justification":             {Type: "STRING", Description: "Scientific explanation supporting the assessment."},
				},
				Required: []string{"proteinAndCaloriesSummary", "proteinSynthesisReached", "justification"},
			},
			"microbiotaAndLongevity": {
				Type:        "OBJECT",
				Description: "Evaluation of gut microbiota diversity, prebiotics, polyphenols, and circadian nutrition.",
				Properties: map[string]Schema{
					"distinctPlantsCount":      {Type: "INTEGER", Description: "Count of distinct plant foods consumed across the analyzed days."},
					"fibersAndPolyphenols":     {Type: "ARRAY", Description: "Key prebiotic fibers, fermented foods, and polyphenols identified.", Items: &Schema{Type: "STRING"}},
					"circadianAndInflammation": {Type: "STRING", Description: "Assessment of fat ratios, glycemic load, systemic inflammation, and eating window relative to sleep."},
				},
				Required: []string{"distinctPlantsCount", "fibersAndPolyphenols", "circadianAndInflammation"},
			},
			"calorieAssessment": {
				Type:        "OBJECT",
				Description: "Caloric sufficiency evaluation and concrete food adjustments.",
				Properties: map[string]Schema{
					"estimatedDailyTargetKcal": {Type: "INTEGER", Description: "Estimated daily caloric target in kcal for the user's goals and activity."},
					"estimatedIntakeKcal":      {Type: "INTEGER", Description: "Estimated average daily caloric intake in kcal from the logged meals."},
					"sufficientForGoals":       {Type: "BOOLEAN", Description: "True if current caloric intake is sufficient to achieve the user's goals."},
					"adjustmentExplanation":    {Type: "STRING", Description: "Clear explanation of whether calories should increase, decrease, or stay the same, including the exact kcal delta."},
					"foodsToAddOrRemove":       {Type: "ARRAY", Description: "Specific foods and gram quantities to add or remove to achieve the caloric target.", Items: &Schema{Type: "STRING"}},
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
				Type:        "ARRAY",
				Description: "Concrete, prioritized nutritional substitutions, reductions, or additions.",
				Items: &Schema{
					Type: "OBJECT",
					Properties: map[string]Schema{
						"type":           {Type: "STRING", Enum: []string{"remove", "substitute", "add_on"}, Description: "Action category: remove, substitute, or add_on."},
						"recommendation": {Type: "STRING", Description: "Hyper-specific, actionable food recommendation respecting all dietary restrictions."},
						"justification":  {Type: "STRING", Description: "Clear scientific justification in plain language."},
					},
					Required: []string{"type", "recommendation", "justification"},
				},
			},
			"routine": {
				Type:        "OBJECT",
				Description: "Optional workout routine; omit unless training adjustments are requested or clearly beneficial for a detected intake/training mismatch.",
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
			"finalComment": {Type: "STRING", Description: "Pragmatic overall assessment explicitly stating whether caloric intake is sufficient for the user's goals."},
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
			Temperature:      0.3,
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
