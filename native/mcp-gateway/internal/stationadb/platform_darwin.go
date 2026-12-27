package stationadb

import "decklab/mcp-gateway/internal/stationusb"

func configurePlatform(c *Client) {
	configureMacUSB(c, localDial, stationusb.ReadMacUSB)
}
