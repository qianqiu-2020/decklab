package stationcases

import (
	"context"
	"regexp"
)

var releaseRunID = regexp.MustCompile("^[0-9a-f]{32}$")

// LoginSequence is derived from the reviewed steps by the plan runner.
// It is never decoded from a client request or a team case definition.
type LoginSequence struct {
	Plan             string
	Step             int
	Previous         string
	Handoff          string
	InitialUserRunID string        `json:"initial_user_run_id,omitempty"`
	Release          *LoginBinding `json:"release,omitempty"`
}

type loginSequenceKey struct{}

func WithLoginSequence(ctx context.Context, link LoginSequence) context.Context {
	return context.WithValue(ctx, loginSequenceKey{}, link)
}

func PlanLogin(ctx context.Context) (LoginSequence, bool) {
	link, ok := ctx.Value(loginSequenceKey{}).(LoginSequence)
	return link, ok
}

func LoginStage(stage string) bool {
	return stage == "team-login" || stage == "team-login-desktop" || stage == "login-desktop"
}

// A rejected password must leave no user session. A subsequent dedicated
// login test needs a fresh session, while a desktop test can resume a lock.
func LoginHandoff(action, nextStage string) string {
	switch {
	case !LoginStage(nextStage):
		return ""
	case action == "reject-password":
		return "verify-empty"
	case nextStage == "team-login":
		return "logout"
	default:
		return "lock"
	}
}

// LoginBinding is produced only after a complete group has been reviewed.
// A group starts after the OS check and, optionally, a candidate check.
type LoginBinding struct {
	Serial, Connection, Key, Device, Profile, Boot string
}

func (b LoginBinding) Stage() string {
	switch groupFor(b.Profile).suite {
	case "login":
		return "team-login"
	case "desktop", "pinyin":
		return "team-login-desktop"
	}
	return ""
}

func (q LoginSequence) ValidRelease() bool {
	b := q.Release
	if b == nil || q.Previous != "" && !releaseRunID.MatchString(q.Previous) || b.Stage() == "" || !setupPlanID.MatchString(q.Plan) ||
		b.Serial == "" || b.Connection == "" || b.Key == "" || !planLabel(b.Device, 256) {
		return false
	}
	r := K1LoginRule(b.Profile)
	start := q.Step - r.Offset
	return (start == 2 || start == 3) && q.Handoff == r.Handoff &&
		(q.Previous == "") == (r.Previous == "") && (b.Boot == "") == (r.Previous == "")
}
