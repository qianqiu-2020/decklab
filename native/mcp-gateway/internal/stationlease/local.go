package stationlease

// Proof is the private evidence the collector presents for a board lease.
type Proof = proof

// Owner holds the current durable lease policy snapshot.
type Owner = owner

// Decision describes a local lease check or transition.
type Decision = decision

// Allocation is the replayable proof supplied by the station's Fleet client.
type Allocation = allocation

type LocalRequest struct {
	Action     string
	Owner      *Owner
	Actor      string
	ClientID   string
	Proof      *Proof
	Allocation *Allocation
	Now        float64
	TTL        int
	Stopped    bool
}

// DecideLocal shares the existing lease policy with the native registry owner.
// The caller verifies expiry and commits the decision in the same transaction.
func DecideLocal(local LocalRequest) (Decision, error) {
	return evaluate(request{Action: local.Action, Owner: local.Owner, Actor: local.Actor,
		Client: local.ClientID, Proof: local.Proof, Allocation: local.Allocation, Now: local.Now,
		TTL: local.TTL, Stopped: local.Stopped})
}
