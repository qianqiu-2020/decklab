package flashplan

// Only the K3 reader knows the meaning of TLV 0x83. Use the same CRC-checked
// image as the serial and MAC. Never substitute a RAM loader's disk choice.
func (image *eepromImage) identityPrioritySource() string {
	if _, present := image.fields[0x83]; !present {
		return "eeprom-unset"
	}
	if medium := image.priority(); medium != "-" {
		return "eeprom:" + medium
	}
	return "eeprom-unrecognized"
}
