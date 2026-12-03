package stationuart

// IdentityEvidence contains already validated probe candidates and current
// registry facts from the collector. Port and session identifiers deliberately
// do not enter identity selection.
type IdentityEvidence struct {
	Reported         string `json:"reported"`
	ReportedUsable   bool   `json:"reported_usable"`
	ReportedConflict bool   `json:"reported_conflict"`
	BootloaderProof  bool   `json:"bootloader_proof"`
	EEPROM           string `json:"eeprom"`
	EEPROMConflict   bool   `json:"eeprom_conflict"`
	SoC              string `json:"soc"`
	SoCConflict      bool   `json:"soc_conflict"`
	SoCKnown         bool   `json:"soc_known"`
	SameSoC          bool   `json:"same_soc"`
	Marker           string `json:"marker"`
	MarkerKnown      bool   `json:"marker_known"`
}

type BoardIdentity struct {
	Serial  string `json:"serial,omitempty"`
	Source  string `json:"source,omitempty"`
	Status  string `json:"status,omitempty"`
	Failure string `json:"failure,omitempty"`
}

func chooseIdentity(observed IdentityEvidence) BoardIdentity {
	keepKnownSoC := observed.SoCKnown && !observed.ReportedConflict
	useSoC := observed.SoC != "" && !observed.SoCConflict && (keepKnownSoC || !observed.SameSoC)
	switch {
	case observed.EEPROM != "" && !observed.EEPROMConflict:
		return BoardIdentity{Serial: observed.EEPROM, Source: "eeprom-onie", Status: "confirmed"}
	case observed.ReportedUsable && !observed.ReportedConflict && observed.BootloaderProof:
		return BoardIdentity{Serial: observed.Reported, Source: "uboot-injected", Status: "confirmed"}
	case observed.Marker != "" && observed.MarkerKnown:
		return BoardIdentity{Serial: observed.Marker, Source: "boot-marker", Status: "provisional"}
	case observed.ReportedUsable && !observed.ReportedConflict:
		return BoardIdentity{Serial: observed.Reported, Source: "device-tree", Status: "confirmed"}
	case useSoC:
		return BoardIdentity{Serial: observed.SoC, Source: "soc-sysfs", Status: "provisional"}
	case observed.Marker != "":
		return BoardIdentity{Serial: observed.Marker, Source: "boot-marker", Status: "provisional"}
	case observed.ReportedConflict && observed.ReportedUsable:
		return BoardIdentity{Failure: "conflicted"}
	default:
		return BoardIdentity{Failure: "unprovisioned"}
	}
}
