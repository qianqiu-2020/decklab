//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"decklab/mcp-gateway/internal/stationtask"
)

type progressPlan struct {
	personal                    bool
	startErr                    error
	status                      int
	started, queried, cancelled []int64
}

func (p *progressPlan) Personal() bool { return p.personal }
func (p *progressPlan) Start(ctx context.Context, id int64) error {
	p.started = append(p.started, id)
	return errors.Join(ctx.Err(), p.startErr)
}
func (p *progressPlan) State(ctx context.Context, id int64) (int, error) {
	p.queried = append(p.queried, id)
	return p.status, ctx.Err()
}
func (p *progressPlan) Cancel(ctx context.Context, id int64) error {
	p.cancelled = append(p.cancelled, id)
	return ctx.Err()
}

type agingPlan struct {
	progressPlan
	start time.Time
	end   time.Duration
}

func (p *agingPlan) State(ctx context.Context, id int64) (int, error) {
	p.queried = append(p.queried, id)
	// Jump between observations so each test exercises the actual wait
	// deadline without issuing a week's worth of status requests.
	for _, next := range []time.Duration{66 * time.Minute, 7 * 24 * time.Hour, p.end} {
		if wait := next - time.Since(p.start); wait > 0 {
			select {
			case <-ctx.Done():
				return 0, ctx.Err()
			case <-time.After(wait):
			}
			break
		}
	}
	if time.Since(p.start) >= p.end {
		return 2, nil
	}
	if len(p.queried) == 1 {
		return 0, errors.New("temporarily offline")
	}
	return 1, nil
}

func TestTeamAgingPlanWindow(t *testing.T) {
	const week = 7 * 24 * time.Hour
	for _, tc := range []struct {
		name     string
		personal bool
		end      time.Duration
	}{
		{"personal-late-receipt", true, week + time.Minute},
		{"lab-late-receipt", false, week + time.Minute},
		{"personal-unconfirmed", true, week + 6*time.Minute},
		{"lab-unconfirmed", false, week + 6*time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				platform := &agingPlan{progressPlan: progressPlan{personal: tc.personal}, start: time.Now(), end: tc.end}
				var terminal []int64
				p := teamProgress{total: 50, write: func(q stationtask.TeamRun) error {
					if q.Action == "terminal" {
						terminal = append(terminal, q.PlatformID)
					}
					return nil
				}}
				err := p.startAndWait(t.Context(), t.Context(), platform, 42)
				elapsed := time.Since(platform.start)
				if !slices.Equal(platform.started, []int64{42}) || !slices.Equal(platform.queried, []int64{42, 42, 42}) || len(platform.cancelled) != 0 {
					t.Fatalf("lost or replayed original plan: %+v", platform)
				}
				if tc.end > week+5*time.Minute {
					if err == nil || elapsed != week+5*time.Minute || len(terminal) != 0 {
						t.Fatalf("unknown outcome: elapsed=%v terminal=%v err=%v", elapsed, terminal, err)
					}
				} else if err != nil || elapsed != tc.end || !slices.Equal(terminal, []int64{42}) {
					t.Fatalf("late receipt: elapsed=%v terminal=%v err=%v", elapsed, terminal, err)
				}
			})
		})
	}
}

func TestTeamProgressLossDoesNotReissueOrStopTracking(t *testing.T) {
	request, cancel := context.WithCancel(t.Context())
	cancel()
	platform := &progressPlan{personal: true, status: 2}
	var phases []string
	var terminal int64
	p := teamProgress{total: 2, write: func(q stationtask.TeamRun) error {
		switch q.Action {
		case "progress":
			var report struct {
				Phase       string
				Done, Total int
				Stages      []struct {
					Phase string
					At    int64 `json:"at_ms"`
				}
			}
			if json.Unmarshal(q.Progress, &report) != nil || report.Done != 0 || report.Total != 2 {
				t.Fatalf("published a verdict before reading results: %s", q.Progress)
			}
			phases = append(phases, report.Phase)
			if len(report.Stages) != len(phases) {
				t.Fatalf("missing phase history: %s", q.Progress)
			}
			for i, stage := range report.Stages {
				if stage.Phase != phases[i] || stage.At <= 0 {
					t.Fatalf("wrong stage: %s", q.Progress)
				}
			}
			return errors.New("progress unavailable")
		case "terminal":
			terminal = q.PlatformID
		default:
			t.Fatalf("unexpected change to personal plan: %s", q.Action)
		}
		return nil
	}}
	if err := p.startAndWait(t.Context(), request, platform, 42); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(phases, []string{"starting-team-plan", "waiting-team-plan"}) ||
		!slices.Equal(platform.started, []int64{42}) || !slices.Equal(platform.queried, []int64{42}) ||
		len(platform.cancelled) != 0 || terminal != 42 {
		t.Fatalf("lost original plan: phases=%v calls=%+v terminal=%d", phases, platform, terminal)
	}
}

func TestTeamProgressRequiresAcknowledgement(t *testing.T) {
	for _, tc := range []struct {
		name     string
		startErr error
		cancel   bool
		want     []string
	}{
		{"unconfirmed", errors.New("no start receipt"), false, []string{"starting-team-plan", "team-plan-unconfirmed"}},
		{"cancelled", nil, true, []string{"starting-team-plan", "waiting-team-plan", "cancel-sent", "terminal", "team-plan-stopped"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancel {
				cancel()
			}
			platform := &progressPlan{startErr: tc.startErr, status: -2}
			var changes []string
			p := teamProgress{total: 1, write: func(q stationtask.TeamRun) error {
				name := q.Action
				if name == "progress" {
					var value struct{ Phase string }
					if err := json.Unmarshal(q.Progress, &value); err != nil {
						t.Fatal(err)
					}
					name = value.Phase
				}
				changes = append(changes, name)
				return nil
			}}
			if err := p.startAndWait(t.Context(), request, platform, 51); err == nil {
				t.Fatal("reported success")
			}
			p.failed()
			if !slices.Equal(changes, tc.want) || !slices.Equal(platform.started, []int64{51}) ||
				(tc.cancel && !slices.Equal(platform.cancelled, []int64{51})) || (!tc.cancel && len(platform.queried) != 0) {
				t.Fatalf("changes=%v calls=%+v", changes, platform)
			}
		})
	}
}

func TestPersonalLongPlanStoppedOnPlatform(t *testing.T) {
	for _, status := range []int{-2, -3} {
		platform := &progressPlan{personal: true, status: status}
		terminal := 0
		p := teamProgress{total: 1000, write: func(q stationtask.TeamRun) error {
			switch q.Action {
			case "progress":
			case "terminal":
				if q.PlatformID != 42 || q.PlatformStatus == nil || *q.PlatformStatus != status {
					t.Fatal(q)
				}
				terminal++
			default:
				t.Fatal("unexpected platform mutation", q.Action)
			}
			return nil
		}}
		err := p.startAndWait(t.Context(), t.Context(), platform, 42)
		if err == nil || errors.Is(err, context.Canceled) != (status == -2) || p.terminal != status || terminal != 1 ||
			len(platform.cancelled) != 0 || !slices.Equal(platform.started, []int64{42}) {
			t.Fatal("wrong outcome for a plan stopped in TitanX", status, err, terminal, platform)
		}
	}
}
