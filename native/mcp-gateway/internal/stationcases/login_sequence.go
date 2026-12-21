package stationcases

import "context"

// LoginSequence is derived from the reviewed steps by the plan runner.
// It is never decoded from a client request or a team case definition.
type LoginSequence struct {
	Plan     string
	Step     int
	Previous string
	Handoff  string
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
