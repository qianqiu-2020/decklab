package stationapi

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

var comName = regexp.MustCompile(`(?i)^COM[1-9][0-9]{0,7}$`)

// An attachment is resolved from the permitted directory once per operation.
// A stable board identity and a temporary serial connection are not interchangeable.
type Attachment struct {
	Key, Serial, Connection string
	Alias                   Object
	Row                     Object
	registryDegraded        bool
}

func (a Attachment) WithSelection(result Object) Object {
	if a.Alias != nil && !has(result, "resolved_device") {
		result["resolved_device"] = a.Alias
	}
	return result
}

func selectorError(status int, code, description string, values ...any) *Failure {
	f := failure(code, fmt.Sprintf(description, values...))
	f.Status = status
	return f
}

func (a Attachment) RegistryDegraded() bool { return a.registryDegraded }

func Select(directory Object, selector string) (Attachment, error) {
	rows := list(directory, "devices")
	var exact, labels []Object
	for _, item := range rows {
		row, _ := item.(Object)
		if row["key"] == selector {
			exact = append(exact, row)
		}
		if row["serial"] == selector || row["label"] == selector {
			labels = append(labels, row)
		}
	}
	var chosen Object
	byPort := false
	if len(exact) == 0 {
		if prefix, alias, ok := strings.Cut(selector, ":"); ok && strings.EqualFold(prefix, "port") {
			alias = strings.TrimSpace(alias)
			if alias == "" {
				return Attachment{}, selectorError(400, "invalid-selector", "port: requires a port alias")
			}
			trimmed, err := Directory(directory, DirectoryOptions{Device: selector})
			if err != nil {
				return Attachment{}, err
			}
			matches := list(trimmed, "devices")
			if len(matches) == 0 {
				return Attachment{}, selectorError(404, "port-not-found", "No board is currently attached to port %s in this grant", alias)
			}
			if len(matches) > 1 {
				return Attachment{}, selectorError(409, "port-ambiguous", "More than one board is attached to port %s in this grant", alias)
			}
			chosen, _ = matches[0].(Object)
			if chosen["port_addressable"] == false || comName.MatchString(str(chosen, "by_path")) &&
				(chosen["management_mode"] != "port" || chosen["port_addressable"] != true) {
				return Attachment{}, selectorError(400, "port-not-addressable", "Port %s is only identified by a Windows COM name; it cannot be addressed by alias", alias)
			}
			byPort = true
		} else {
			exact = labels
		}
	}
	if len(exact) == 1 {
		chosen = exact[0]
	}
	if chosen == nil || str(chosen, "key") == "" {
		return Attachment{}, errors.New("Device selector must match exactly one key/label or serial; run devices and use the full key")
	}
	a := Attachment{Key: str(chosen, "key"), Serial: str(chosen, "serial"), Connection: str(chosen, "connection_id"), Row: chosen}
	a.registryDegraded = directory["registry_degraded"] == true || chosen["registry_degraded"] == true
	if byPort {
		a.Alias = Object{"selector": selector, "key": a.Key, "connection_id": a.Connection, "serial": a.Serial, "port_alias": chosen["port_alias"]}
	}
	return a, nil
}
