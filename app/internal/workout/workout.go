// Package workout
package workout

import (
	"context"
	"errors"
	"time"
)

var (
	ErrAuthExpired       = errors.New("hevy authentication expired or login required; please renew the session via visible login")
	ErrExportUnavailable = errors.New("hevy export control is unavailable on the settings page")
	ErrDownloadFailed    = errors.New("hevy CSV download failed")
	ErrInvalidCSV        = errors.New("invalid hevy CSV export")
)

type CacheState int

const (
	StateNotLoaded CacheState = iota
	StateLoading
	StateReady
	StateFailed
)

func (s CacheState) String() string {
	switch s {
	case StateNotLoaded:
		return "NotLoaded"
	case StateLoading:
		return "Loading"
	case StateReady:
		return "Ready"
	case StateFailed:
		return "Failed"
	default:
		return "Unknown"
	}
}

type ExerciseSet struct {
	ExerciseTitle   string
	SupersetID      string
	ExerciseNotes   string
	SetIndex        int
	SetType         string
	WeightKg        *float64
	Reps            *int
	DistanceKm      *float64
	DurationSeconds *int
	RPE             *float64
}

type Workout struct {
	Title       string
	StartTime   time.Time
	EndTime     time.Time
	Description string
	Sets        []ExerciseSet
}

type Exporter interface {
	ExportCSV(ctx context.Context) ([]byte, error)
}

type WorkoutTool interface {
	Get(ctx context.Context, days int) ([]*Workout, error)
	State() CacheState
	Close()
}
