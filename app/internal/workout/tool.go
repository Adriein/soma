package workout

import (
	"bytes"
	"context"
	"sync"

	"github.com/adriein/soma/app/pkg/helper/clock"
	"github.com/rotisserie/eris"
)

type loadCall struct {
	done     chan struct{}
	workouts []*Workout
	err      error
}

// SessionManager owns the per-Soma-session in-memory Hevy workout cache and
// coordinates concurrent requests so at most one browser export runs at a time.
type SessionManager struct {
	mu       sync.Mutex
	state    CacheState
	workouts []*Workout
	inFlight *loadCall
	closed   bool
	exporter Exporter
}

func NewSessionManager(exporter Exporter) *SessionManager {
	return &SessionManager{
		state:    StateNotLoaded,
		exporter: exporter,
	}
}

func (m *SessionManager) State() CacheState {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state
}

func (m *SessionManager) getAll(ctx context.Context) ([]*Workout, error) {
	if err := ctx.Err(); err != nil {
		return nil, eris.Wrap(err, "context canceled before fetching workouts")
	}

	m.mu.Lock()
	if m.state == StateReady {
		cached := copyWorkouts(m.workouts)
		m.mu.Unlock()
		return cached, nil
	}

	if m.state == StateLoading && m.inFlight != nil {
		call := m.inFlight
		m.mu.Unlock()
		return awaitLoad(ctx, call)
	}

	call := &loadCall{done: make(chan struct{})}
	m.state = StateLoading
	m.closed = false
	m.inFlight = call
	m.mu.Unlock()

	// Decouple the shared export from a single caller's cancellation so concurrent
	// waiters are not aborted if one caller disconnects.
	workouts, err := m.fetchAndParse(context.WithoutCancel(ctx))

	m.mu.Lock()

	if m.closed {
		m.workouts = nil
		m.state = StateNotLoaded
		call.err = err
		if err == nil {
			call.workouts = workouts
		}
	} else if err != nil {
		m.workouts = nil
		m.state = StateFailed
		call.err = err
	} else {
		m.workouts = workouts
		m.state = StateReady
		call.workouts = copyWorkouts(workouts)
	}

	m.inFlight = nil
	close(call.done)
	m.mu.Unlock()

	if err != nil {
		return nil, err
	}

	return copyWorkouts(workouts), nil
}

// Get returns workouts from the last `days` days, filtering the in-memory cache
// without triggering another browser launch or CSV download.
func (m *SessionManager) Get(ctx context.Context, days int) ([]*Workout, error) {
	all, err := m.getAll(ctx)
	if err != nil {
		return nil, eris.Wrap(err, "loading workouts")
	}

	if days <= 0 {
		return all, nil
	}

	cutoff := clock.Now().AddDate(0, 0, -days)
	filtered := make([]*Workout, 0, len(all))
	for _, w := range all {
		if !w.StartTime.Before(cutoff) {
			filtered = append(filtered, w)
		}
	}

	return filtered, nil
}

// Close releases all in-memory workout data when Soma exits.
func (m *SessionManager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.closed = true
	m.workouts = nil
	if m.state != StateLoading {
		m.state = StateNotLoaded
	}
}

func (m *SessionManager) fetchAndParse(ctx context.Context) ([]*Workout, error) {
	rawCSV, err := m.exporter.ExportCSV(ctx)
	if err != nil {
		return nil, eris.Wrap(err, "exporting Hevy workout CSV")
	}

	workouts, err := ParseHevyCSV(bytes.NewReader(rawCSV))
	if err != nil {
		return nil, eris.Wrap(err, "parsing Hevy workout CSV")
	}

	return workouts, nil
}

func awaitLoad(ctx context.Context, call *loadCall) ([]*Workout, error) {
	select {
	case <-call.done:
		if call.err != nil {
			return nil, eris.Wrap(call.err, "waiting for in-flight workout load")
		}
		return copyWorkouts(call.workouts), nil
	case <-ctx.Done():
		return nil, eris.Wrap(ctx.Err(), "context canceled while waiting for workout load")
	}
}

func copyWorkouts(src []*Workout) []*Workout {
	if src == nil {
		return nil
	}
	out := make([]*Workout, len(src))
	copy(out, src)
	return out
}
