package stationapi

// AgentCommandFrame shares the interactive shell framing with the private
// worker. The caller owns transport, lease checks, and cursor validation.
func AgentCommandFrame(command string) (string, func([]byte) (string, int), error) {
	nonce := RandomID(12)
	line, err := frameCommand(command, nonce)
	if err != nil {
		return "", nil, err
	}
	return line, func(b []byte) (string, int) { return parseFrame(b, nonce) }, nil
}
