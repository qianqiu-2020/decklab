package stationlease

import (
	"encoding/json"
	"errors"
	"strings"
)

type maintenanceResource struct {
	Name      string `json:"name"`
	Held      bool   `json:"held"`
	Active    bool   `json:"active"`
	Exclusive bool   `json:"exclusive"`
}

type maintenanceTarget struct {
	Present            bool   `json:"present"`
	Serial             string `json:"serial"`
	Generation         string `json:"generation"`
	ExpectedSerial     string `json:"expected_serial"`
	ExpectedGeneration string `json:"expected_generation"`
}

type maintenanceRequest struct {
	Operation      string                `json:"operation"`
	Resources      []maintenanceResource `json:"resources"`
	BackgroundTask bool                  `json:"background_task"`
	Target         *maintenanceTarget    `json:"target"`
}

type maintenanceDecision struct {
	Code      string   `json:"code"`
	Resource  string   `json:"resource,omitempty"`
	Resources []string `json:"resources,omitempty"`
}

func planMaintenance(req maintenanceRequest) (maintenanceDecision, error) {
	switch req.Operation {
	case "admit":
		if len(req.Resources) == 0 || len(req.Resources) > 34 || req.BackgroundTask {
			return maintenanceDecision{}, errors.New("invalid maintenance admission scope")
		}
	case "exclusive", "lease-idle":
		if len(req.Resources) != 1 || req.Target != nil || !strings.HasPrefix(req.Resources[0].Name, "board:") {
			return maintenanceDecision{}, errors.New("invalid maintenance board scope")
		}
	default:
		return maintenanceDecision{}, errors.New("unknown maintenance operation")
	}
	selected := make([]string, 0, len(req.Resources))
	for _, resource := range req.Resources {
		if resource.Name == "" || len(selected) != 0 && resource.Name <= selected[len(selected)-1] {
			return maintenanceDecision{}, errors.New("invalid maintenance resource ordering")
		}
		selected = append(selected, resource.Name)
	}
	for _, resource := range req.Resources {
		if resource.Held {
			return maintenanceDecision{Code: "held", Resource: resource.Name}, nil
		}
	}
	for _, resource := range req.Resources {
		if req.Operation == "exclusive" && resource.Exclusive {
			return maintenanceDecision{Code: "exclusive-active", Resource: resource.Name}, nil
		}
		if resource.Active {
			return maintenanceDecision{Code: "local-activity", Resource: resource.Name}, nil
		}
	}
	if req.Operation == "lease-idle" && req.BackgroundTask {
		return maintenanceDecision{Code: "background-task"}, nil
	}
	if target := req.Target; target != nil && (!target.Present || target.Generation == "" ||
		target.Generation != target.ExpectedGeneration || target.Serial != target.ExpectedSerial) {
		return maintenanceDecision{Code: "stale-target"}, nil
	}
	return maintenanceDecision{Code: "allow", Resources: selected}, nil
}

// EvaluateMaintenance plans one claim using the collector's published store
// and live operation snapshot. The collector retains the sole write locks.
func EvaluateMaintenance(payload json.RawMessage) ([]byte, error) {
	var req maintenanceRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, errors.New("invalid station maintenance request")
	}
	plan, err := planMaintenance(req)
	if err != nil {
		return nil, err
	}
	return json.Marshal(plan)
}
