package stationtask

import "errors"

// QueueSnapshot describes the current durable row. The collector applies the
// plan against that row before invoking any adapter or sending a cancel signal.
type queueSnapshot struct {
	Operation        string `json:"operation"`
	State            string `json:"state"`
	Outcome          string `json:"outcome"`
	Actor            string `json:"actor"`
	Requester        string `json:"requester"`
	CancelRequested  bool   `json:"cancel_requested"`
	TracksOutcome    bool   `json:"tracks_outcome"`
	CleanupUncertain bool   `json:"cleanup_uncertain"`
}

type queuePlan struct {
	Action  string `json:"action"`
	State   string `json:"state"`
	Outcome string `json:"outcome"`
	Hold    string `json:"hold"`
}

type issueSnapshot struct {
	State           string `json:"state"`
	CancelRequested bool   `json:"cancel_requested"`
}

func planIssue(row issueSnapshot) string {
	if row.CancelRequested {
		return "cancelled"
	}
	if row.State != "running" {
		return "inactive"
	}
	// A task can explicitly issue several steps. The durable running state
	// and cancel flag authorize each step, regardless of the previous outcome.
	return "issue"
}

func planQueue(row queueSnapshot) (queuePlan, error) {
	queued, active := row.State == "queued", row.State == "running"
	unstarted := queued && row.Outcome == "not-issued" && !row.CleanupUncertain
	plan := queuePlan{Action: "unchanged", Hold: "keep"}
	if row.Operation == "cancel" {
		if row.Requester != "web" && row.Requester != row.Actor {
			plan.Action = "forbidden"
		} else if unstarted {
			return queuePlan{"cancel", "cancelled", "not-issued", "release-active"}, nil
		} else if queued || active {
			plan.Action = "signal"
		}
		return plan, nil
	}
	if row.Operation != "claim" {
		return queuePlan{}, errors.New("unknown task queue operation")
	}
	if !queued {
		return plan, nil
	}
	if row.CancelRequested {
		if unstarted {
			return queuePlan{"cancel", "cancelled", "not-issued", "release-active"}, nil
		}
		return queuePlan{"cancel", "cancelled", "unknown", "keep"}, nil
	}
	if !unstarted {
		return queuePlan{}, errors.New("queued task has unresolved execution evidence")
	}
	outcome := "issued"
	if row.TracksOutcome {
		outcome = "not-issued"
	}
	return queuePlan{"start", "running", outcome, "keep"}, nil
}
