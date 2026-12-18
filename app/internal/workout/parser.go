package workout

import (
	"encoding/csv"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/adriein/soma/app/pkg/helper/clock"
	"github.com/rotisserie/eris"
)

var hevyTimeLayouts = []string{
	"2 Jan 2006, 15:04",
	"02 Jan 2006, 15:04",
	time.RFC3339,
	"2006-01-02 15:04:05",
	"2006-01-02 15:04",
	"2006-01-02T15:04:05",
}

const lbsToKg = 0.45359237
const milesToKm = 1.609344

// ParseHevyCSV parses and validates a Hevy CSV export in memory without writing to disk.
func ParseHevyCSV(r io.Reader) ([]*Workout, error) {
	reader := csv.NewReader(r)
	reader.FieldsPerRecord = -1

	headers, err := reader.Read()
	if err != nil {
		if err == io.EOF {
			return nil, eris.Wrap(ErrInvalidCSV, "CSV export is empty")
		}
		return nil, eris.Wrapf(ErrInvalidCSV, "failed reading CSV header: %v", err)
	}

	colIdx := make(map[string]int, len(headers))
	for i, h := range headers {
		normalized := strings.TrimSpace(strings.TrimPrefix(h, "\ufeff"))
		colIdx[strings.ToLower(normalized)] = i
	}

	for _, required := range []string{"title", "start_time", "exercise_title"} {
		if _, ok := colIdx[required]; !ok {
			return nil, eris.Wrapf(ErrInvalidCSV, "missing required column %q", required)
		}
	}

	loc := clock.Location()

	var workouts []*Workout
	workoutByKey := make(map[string]*Workout)

	rowNum := 1
	for {
		row, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, eris.Wrapf(ErrInvalidCSV, "failed reading CSV row %d: %v", rowNum+1, err)
		}
		rowNum++

		if len(row) == 0 || (len(row) == 1 && strings.TrimSpace(row[0]) == "") {
			continue
		}

		title := cell(row, colIdx, "title")
		startStr := cell(row, colIdx, "start_time")
		exerciseTitle := cell(row, colIdx, "exercise_title")

		if title == "" || startStr == "" || exerciseTitle == "" {
			return nil, eris.Wrapf(ErrInvalidCSV, "row %d missing required value (title, start_time, or exercise_title)", rowNum)
		}

		startTime, err := parseHevyTime(startStr, loc)
		if err != nil {
			return nil, eris.Wrapf(ErrInvalidCSV, "row %d invalid start_time %q: %v", rowNum, startStr, err)
		}

		var endTime time.Time
		if endStr := cell(row, colIdx, "end_time"); endStr != "" {
			endTime, err = parseHevyTime(endStr, loc)
			if err != nil {
				return nil, eris.Wrapf(ErrInvalidCSV, "row %d invalid end_time %q: %v", rowNum, endStr, err)
			}
		}

		set, err := parseExerciseSet(row, colIdx, exerciseTitle, rowNum)
		if err != nil {
			return nil, err
		}

		key := fmt.Sprintf("%s|%d", title, startTime.Unix())
		w, exists := workoutByKey[key]
		if !exists {
			w = &Workout{
				Title:       title,
				StartTime:   startTime,
				EndTime:     endTime,
				Description: cell(row, colIdx, "description"),
			}
			workoutByKey[key] = w
			workouts = append(workouts, w)
		}
		w.Sets = append(w.Sets, set)
	}

	return workouts, nil
}

func parseExerciseSet(row []string, colIdx map[string]int, exerciseTitle string, rowNum int) (ExerciseSet, error) {
	set := ExerciseSet{
		ExerciseTitle: exerciseTitle,
		SupersetID:    cell(row, colIdx, "superset_id"),
		ExerciseNotes: cell(row, colIdx, "exercise_notes"),
		SetType:       cell(row, colIdx, "set_type"),
	}

	if idxStr := cell(row, colIdx, "set_index"); idxStr != "" {
		v, err := strconv.Atoi(idxStr)
		if err != nil {
			return ExerciseSet{}, eris.Wrapf(ErrInvalidCSV, "row %d invalid set_index %q", rowNum, idxStr)
		}
		set.SetIndex = v
	}

	if wKg, err := parseOptionalFloat(cell(row, colIdx, "weight_kg")); err != nil {
		return ExerciseSet{}, eris.Wrapf(ErrInvalidCSV, "row %d invalid weight_kg", rowNum)
	} else if wKg != nil {
		set.WeightKg = wKg
	} else if wLbs, err := parseOptionalFloat(cell(row, colIdx, "weight_lbs")); err != nil {
		return ExerciseSet{}, eris.Wrapf(ErrInvalidCSV, "row %d invalid weight_lbs", rowNum)
	} else if wLbs != nil {
		converted := *wLbs * lbsToKg
		set.WeightKg = &converted
	}

	if reps, err := parseOptionalInt(cell(row, colIdx, "reps")); err != nil {
		return ExerciseSet{}, eris.Wrapf(ErrInvalidCSV, "row %d invalid reps", rowNum)
	} else {
		set.Reps = reps
	}

	if dKm, err := parseOptionalFloat(cell(row, colIdx, "distance_km")); err != nil {
		return ExerciseSet{}, eris.Wrapf(ErrInvalidCSV, "row %d invalid distance_km", rowNum)
	} else if dKm != nil {
		set.DistanceKm = dKm
	} else if dMi, err := parseOptionalFloat(cell(row, colIdx, "distance_miles")); err != nil {
		return ExerciseSet{}, eris.Wrapf(ErrInvalidCSV, "row %d invalid distance_miles", rowNum)
	} else if dMi != nil {
		converted := *dMi * milesToKm
		set.DistanceKm = &converted
	}

	if dur, err := parseOptionalInt(cell(row, colIdx, "duration_seconds")); err != nil {
		return ExerciseSet{}, eris.Wrapf(ErrInvalidCSV, "row %d invalid duration_seconds", rowNum)
	} else {
		set.DurationSeconds = dur
	}

	if rpe, err := parseOptionalFloat(cell(row, colIdx, "rpe")); err != nil {
		return ExerciseSet{}, eris.Wrapf(ErrInvalidCSV, "row %d invalid rpe", rowNum)
	} else {
		set.RPE = rpe
	}

	return set, nil
}

func cell(row []string, colIdx map[string]int, col string) string {
	idx, ok := colIdx[col]
	if !ok || idx >= len(row) {
		return ""
	}
	return strings.TrimSpace(row[idx])
}

func parseHevyTime(raw string, loc *time.Location) (time.Time, error) {
	for _, layout := range hevyTimeLayouts {
		if t, err := time.ParseInLocation(layout, raw, loc); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("unrecognized timestamp format %q", raw)
}

func parseOptionalFloat(raw string) (*float64, error) {
	if raw == "" {
		return nil, nil
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return nil, err
	}
	return &v, nil
}

func parseOptionalInt(raw string) (*int, error) {
	if raw == "" {
		return nil, nil
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return nil, err
	}
	return &v, nil
}
