package stationuart

import "sort"

// LinkEvidence contains collector observations scoped to the current caller.
// It omits credentials, command text and mutable board references.
type LinkEvidence struct {
	SerialOnly        bool     `json:"serial_only"`
	UartAlive         bool     `json:"uart_alive"`
	UartKnown         bool     `json:"uart_known"`
	UartLocation      string   `json:"uart_location"`
	AdbState          string   `json:"adb_state"`
	AdbLocation       string   `json:"adb_location"`
	FlashState        string   `json:"flash_state"`
	FlashLocation     string   `json:"flash_location"`
	FlashAvailable    bool     `json:"flash_available"`
	FlashConfigured   bool     `json:"flash_configured"`
	FlashSupported    bool     `json:"flash_supported"`
	IdentityError     bool     `json:"identity_error"`
	IdentityConflict  bool     `json:"identity_conflict"`
	SshActive         bool     `json:"ssh_active"`
	SshAddress        bool     `json:"ssh_address"`
	SshService        bool     `json:"ssh_service"`
	SshSaved          bool     `json:"ssh_saved"`
	ControlActions    []string `json:"control_actions"`
	ControlProviders  []string `json:"control_providers"`
	ManagementReached bool     `json:"management_reached"`

	ControlRoutes map[string][]string `json:"control_routes"`
}

type Link struct {
	State        string    `json:"state"`
	Capabilities []string  `json:"capabilities"`
	Location     string    `json:"location,omitempty"`
	Configured   *bool     `json:"configured,omitempty"`
	Providers    *[]string `json:"providers,omitempty"`
	Label        string    `json:"label"`

	Routes map[string][]string `json:"routes,omitempty"`
}

type BoardLinks struct {
	Serial   Link  `json:"serial"`
	Adb      *Link `json:"adb,omitempty"`
	Fastboot *Link `json:"fastboot,omitempty"`
	Ssh      *Link `json:"ssh,omitempty"`
	Control  *Link `json:"control,omitempty"`
}

func availability(state, label, location, capability string) Link {
	link := Link{State: state, Capabilities: []string{}, Location: location, Label: label}
	if capability != "" && (state == "connected" || state == "observed") {
		link.Capabilities = append(link.Capabilities, capability)
	}
	return link
}

func usbAvailability(observation, label, location, capability string) Link {
	var state string
	switch observation {
	case "verified":
		state = "connected"
	case "registered":
		state = "configured"
	case "last_verified":
		state = "last_seen"
	case "ambiguous":
		state = "ambiguous"
	default:
		state = "unknown"
	}
	return availability(state, label, location, capability)
}

func projectLinks(evidence LinkEvidence) BoardLinks {
	uart := "unknown"
	switch {
	case evidence.UartAlive:
		uart = "connected"
	case evidence.UartKnown:
		uart = "offline"
	}
	result := BoardLinks{Serial: availability(uart, "串口", evidence.UartLocation, "serial")}
	if evidence.SerialOnly {
		return result
	}
	adb := usbAvailability(evidence.AdbState, "ADB", evidence.AdbLocation, "adb")
	flash := usbAvailability(evidence.FlashState, "Fastboot", evidence.FlashLocation, "flash")
	flash.Configured = &evidence.FlashConfigured
	switch {
	case !evidence.FlashAvailable || flash.State == "ambiguous" || evidence.IdentityError:
		flash.Capabilities = []string{}
	case evidence.FlashConfigured:
		flash.Capabilities = []string{}
		if evidence.FlashSupported {
			flash.Capabilities = []string{"flash"}
		}
		if flash.State == "unknown" {
			flash.State = "configured"
		}
	}
	if len(flash.Capabilities) > 0 && evidence.IdentityConflict {
		flash.State, flash.Capabilities = "ambiguous", []string{}
	}
	var sshState string
	switch {
	case evidence.SshActive:
		sshState = "connected"
	case evidence.SshAddress && evidence.UartAlive && evidence.SshService:
		sshState = "observed"
	case evidence.SshSaved:
		sshState = "configured"
	case evidence.SshAddress:
		sshState = "last_seen"
	default:
		sshState = "unknown"
	}
	ssh := availability(sshState, "SSH", "", "ssh")
	control := availability("unknown", "板卡控制", "", "")
	if evidence.ManagementReached {
		control.State = "connected"
	} else if len(evidence.ControlActions) > 0 {
		control.State = "configured"
	}
	for _, action := range evidence.ControlActions {
		control.Capabilities = append(control.Capabilities, "hardware-"+action)
		if route := evidence.ControlRoutes[action]; len(route) != 0 {
			if control.Routes == nil {
				control.Routes = make(map[string][]string)
			}
			control.Routes[action] = route
		}
	}
	providers := []string{}
	seen := map[string]bool{}
	for _, provider := range evidence.ControlProviders {
		if !seen[provider] {
			providers = append(providers, provider)
			seen[provider] = true
		}
	}
	sort.Strings(providers)
	control.Providers = &providers
	result.Adb, result.Fastboot, result.Ssh, result.Control = &adb, &flash, &ssh, &control
	return result
}

func linkSnapshots(rows []LinkEvidence) []BoardLinks {
	links := make([]BoardLinks, 0, len(rows))
	for _, evidence := range rows {
		links = append(links, projectLinks(evidence))
	}
	return links
}
