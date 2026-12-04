// Package stationadb serves the collector's native transports and policies.
// Its supervisor retains board identity, authorization and the shared session log.
package stationadb

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"decklab/mcp-gateway/internal/homeassistant"
	"decklab/mcp-gateway/internal/redfish"
	"decklab/mcp-gateway/internal/spacemitbmc"
	"decklab/mcp-gateway/internal/stationuart"
)

const (
	stdinChannel  byte = 0
	stdoutChannel byte = 1
	stderrChannel byte = 2
	exitChannel   byte = 3
	closeStdin    byte = 4
	resizeChannel byte = 5
	// These channels are private to the station's authenticated loopback service.
	readyChannel   byte = 6
	errorChannel   byte = 7
	usbChannel     byte = 8
	policyChannel  byte = 9
	uartHealth     byte = 10
	comWritten     byte = 11
	comUnsupported byte = 12
	sshAuthDenied  byte = 16
	frameLimit          = 1 << 20
	setupTimeout        = 5 * time.Second
)

type request struct {
	Key            string                      `json:"key"`
	Operation      string                      `json:"operation"`
	TransportID    string                      `json:"transport_id"`
	Serial         string                      `json:"serial"`
	BootID         string                      `json:"boot_id"`
	IdentityScript string                      `json:"identity_script"`
	Rows           int                         `json:"rows"`
	Cols           int                         `json:"cols"`
	UART           *stationuart.CaptureRequest `json:"uart"`
	COMSession     string                      `json:"com_session"`
	SSH            *sshRequest                 `json:"ssh"`
	SSHHostKeys    [][]string                  `json:"ssh_host_keys"`
	SSHConnection  string                      `json:"ssh_connection"`
	ADBFileToken   string                      `json:"adb_file_token"`
	Redfish        *redfish.Target             `json:"redfish"`
	BMC            *spacemitbmc.Target         `json:"bmc"`
	HomeAssistant  *homeassistant.Target       `json:"home_assistant"`
	Relay          *relayRequest               `json:"relay"`
}

type frame struct {
	channel byte
	data    []byte
}

var comSessionPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)
var bootIDPattern = regexp.MustCompile(`^[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}$`)
var resizePattern = regexp.MustCompile(`^[0-9]{1,3}x[0-9]{1,3},0x0\x00$`)

func readFrame(reader io.Reader) (frame, error) {
	var header [5]byte
	if _, err := io.ReadFull(reader, header[:]); err != nil {
		return frame{}, err
	}
	size := binary.LittleEndian.Uint32(header[1:])
	if size > frameLimit {
		return frame{}, errors.New("ADB 终端数据长度无效")
	}
	data := make([]byte, size)
	_, err := io.ReadFull(reader, data)
	return frame{header[0], data}, err
}

func (f frame) write(writer io.Writer) error {
	var header [5]byte
	header[0] = f.channel
	binary.LittleEndian.PutUint32(header[1:], uint32(len(f.data)))
	if _, err := writer.Write(header[:]); err != nil {
		return err
	}
	if len(f.data) == 0 {
		return nil
	}
	_, err := writer.Write(f.data)
	return err
}

func readRequest(reader *bufio.Reader, key string) (request, error) {
	var req request
	line, err := reader.ReadSlice('\n')
	if err != nil || json.Unmarshal(line, &req) != nil {
		return req, errors.New("无法读取 ADB 终端启动参数")
	}
	if subtle.ConstantTimeCompare([]byte(req.Key), []byte(key)) != 1 {
		return req, errors.New("ADB 终端组件鉴权失败")
	}
	if req.Operation == "write-com-guarded" {
		if !comSessionPattern.MatchString(req.COMSession) || req.UART != nil {
			return req, errors.New("Windows COM 写入目标无效")
		}
		return req, nil
	}
	if req.Operation == "list-usb" || req.Operation == "station-policy" || req.Operation == "write-com" ||
		((req.Operation == "open-uart" || req.Operation == "open-com") && req.UART != nil) {
		return req, nil
	}
	if (req.Operation == "run-command" || req.Operation == "run-adb-transfer") && validTransportID(req.TransportID) {
		return req, nil
	}
	if req.Operation == "stop-adb-transfer" && len(req.ADBFileToken) == 64 {
		return req, nil
	}
	if req.Operation == "serial-relay" && req.Relay != nil && req.Relay.valid() {
		return req, nil
	}
	if req.Operation == "home-assistant-control" && req.HomeAssistant != nil && req.HomeAssistant.Valid() {
		return req, nil
	}
	if req.Operation == "home-assistant-inventory" && req.HomeAssistant != nil && req.HomeAssistant.ValidInventory() {
		return req, nil
	}
	if req.Operation == "bmc-control" && req.BMC != nil && req.BMC.Valid() {
		return req, nil
	}
	if req.Operation == "bmc-observe" {
		if req.BMC == nil || !req.BMC.ValidObservation() {
			return req, errors.New("invalid BMC observation target")
		}
		return req, nil
	}
	if req.Operation == "redfish-control" && req.Redfish != nil && req.Redfish.Valid() {
		return req, nil
	}
	if req.Operation == "open-ssh" {
		if req.SSH == nil || !req.SSH.valid() {
			return req, errors.New("本机 SSH 参数无效")
		}
		return req, nil
	}
	if req.Operation == "prepare-ssh-command" && req.SSH != nil && req.SSH.validLogin() && len(req.SSHHostKeys) > 0 {
		return req, nil
	}
	if req.Operation == "start-ssh-command" && len(req.SSHConnection) == 64 {
		return req, nil
	}
	if req.Operation != "open-terminal" || !validTransportID(req.TransportID) ||
		len(req.Serial) == 0 || len(req.Serial) > 100 || strings.ContainsAny(req.Serial, "\x00\r\n") ||
		!bootIDPattern.MatchString(req.BootID) || req.IdentityScript == "" ||
		req.Rows < 5 || req.Rows > 200 || req.Cols < 20 || req.Cols > 500 {
		return req, errors.New("ADB 终端启动参数无效")
	}
	return req, nil
}

func validTransportID(value string) bool {
	id, err := strconv.ParseUint(value, 10, 64)
	return err == nil && id != 0 && strconv.FormatUint(id, 10) == value
}

func smartRequest(conn net.Conn, service string) error {
	if len(service) > 0xffff {
		return errors.New("ADB 终端服务参数过长")
	}
	if _, err := fmt.Fprintf(conn, "%04x%s", len(service), service); err != nil {
		return err
	}
	var status [4]byte
	if _, err := io.ReadFull(conn, status[:]); err != nil {
		return err
	}
	if string(status[:]) != "OKAY" {
		return errors.New("ADB 未确认连接")
	}
	return nil
}

func shellQuote(text string) string {
	return "'" + strings.ReplaceAll(text, "'", "'\"'\"'") + "'"
}

func open(conn net.Conn, req request) (frame, error) {
	if err := conn.SetDeadline(time.Now().Add(setupTimeout)); err != nil {
		return frame{}, err
	}
	if err := smartRequest(conn, "host:transport-id:"+req.TransportID); err != nil {
		return frame{}, err
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return frame{}, err
	}
	marker := hex.EncodeToString(nonce[:])
	command := req.IdentityScript + "\n[ \"$serial\" = " + shellQuote(req.Serial) +
		" ] && [ \"$(cat /proc/sys/kernel/random/boot_id)\" = " + shellQuote(req.BootID) +
		" ] || exit 125\nprintf '%s' " + marker + "\nexec /bin/sh -i"
	if err := smartRequest(conn, "shell,v2,TERM=xterm-256color,pty:"+command); err != nil {
		return frame{}, err
	}
	var prefix []byte
	for len(prefix) <= 4096 {
		part, err := readFrame(conn)
		if err != nil {
			return frame{}, errors.New("ADB 终端身份确认超时或连接已断开")
		}
		if part.channel != stdoutChannel && part.channel != stderrChannel {
			return frame{}, errors.New("ADB 终端未确认板卡和启动编号")
		}
		prefix = append(prefix, part.data...)
		if start := bytes.Index(prefix, []byte(marker)); start >= 0 && start <= 4096 {
			size := frame{resizeChannel, []byte(fmt.Sprintf("%dx%d,0x0\x00", req.Rows, req.Cols))}
			if err := size.write(conn); err != nil {
				return frame{}, err
			}
			return frame{stdoutChannel, prefix[start+len(marker):]}, conn.SetDeadline(time.Time{})
		}
	}
	return frame{}, errors.New("ADB 终端身份确认超时")
}

func forwardInput(reader io.Reader, conn net.Conn) {
	defer conn.Close()
	for {
		data, err := readFrame(reader)
		if err != nil {
			return
		}
		if data.channel != stdinChannel && (data.channel != resizeChannel || !resizePattern.Match(data.data)) {
			return
		}
		if conn.SetWriteDeadline(time.Now().Add(setupTimeout)) != nil || data.write(conn) != nil {
			return
		}
	}
}

func serve(client net.Conn, key string, authenticated func(), dial func() (net.Conn, error), com *comService,
	sshCommand *sshCommandService, adbFiles *adbFileService,
) error {
	if err := client.SetDeadline(time.Now().Add(2 * setupTimeout)); err != nil {
		return err
	}
	input := bufio.NewReaderSize(client, 1<<17)
	req, err := readRequest(input, key)
	if err != nil {
		return err
	}
	authenticated()
	if req.Operation == "station-policy" {
		return servePolicies(input, client)
	}
	if req.Operation == "open-uart" {
		return serveUART(input, client, *req.UART)
	}
	if req.Operation == "open-com" {
		return com.capture(input, client, *req.UART)
	}
	if req.Operation == "write-com" {
		return com.write(input, client, req.COMSession)
	}
	if req.Operation == "write-com-guarded" {
		return com.writeGuarded(input, client, req.COMSession)
	}
	if req.Operation == "serial-relay" {
		return serveRelay(input, client, *req.Relay)
	}
	if req.Operation == "home-assistant-control" {
		return serveHomeAssistant(input, client, *req.HomeAssistant)
	}
	if req.Operation == "home-assistant-inventory" {
		return serveHomeAssistantInventory(input, client, *req.HomeAssistant)
	}
	if req.Operation == "bmc-control" {
		return serveBMC(input, client, *req.BMC)
	}
	if req.Operation == "bmc-observe" {
		return serveBMCObservation(client, *req.BMC)
	}
	if req.Operation == "redfish-control" {
		return serveRedfish(input, client, *req.Redfish)
	}
	if req.Operation == "open-ssh" {
		return serveSSH(input, client, *req.SSH)
	}
	if req.Operation == "prepare-ssh-command" {
		return sshCommand.prepare(input, client, *req.SSH, req.SSHHostKeys)
	}
	if req.Operation == "start-ssh-command" {
		return sshCommand.start(input, client, req.SSHConnection)
	}
	if req.Operation == "stop-adb-transfer" {
		return adbFiles.stop(client, req.ADBFileToken)
	}
	if req.Operation == "list-usb" {
		transports, err := listUSB(dial)
		if err != nil {
			return err
		}
		data, err := json.Marshal(transports)
		if err != nil {
			return err
		}
		return (frame{usbChannel, data}).write(client)
	}
	if req.Operation == "run-command" || req.Operation == "run-adb-transfer" {
		supported, err := supportsRawCommand(dial, req.TransportID)
		if err != nil {
			return errors.New("控制机无法确认 ADB 命令能力")
		}
		if !supported {
			return (frame{channel: commandUnsupported}).write(client)
		}
	}
	conn, err := dial()
	if err != nil {
		return errors.New("控制机暂时无法连接 ADB 服务")
	}
	defer conn.Close()
	if req.Operation == "run-command" {
		return serveCommand(input, client, conn, req.TransportID, "")
	}
	if req.Operation == "run-adb-transfer" {
		return adbFiles.run(input, client, conn, req.TransportID)
	}
	initial, err := open(conn, req)
	if err != nil {
		return err
	}
	if err := (frame{channel: readyChannel}).write(client); err != nil {
		return err
	}
	if len(initial.data) > 0 {
		if err := initial.write(client); err != nil {
			return err
		}
	}
	if err := client.SetDeadline(time.Time{}); err != nil {
		return err
	}
	go forwardInput(input, conn)
	for {
		data, err := readFrame(conn)
		if err != nil {
			return errors.New("ADB USB 连接已断开")
		}
		switch data.channel {
		case stdoutChannel, stderrChannel:
			if err := data.write(client); err != nil {
				return err
			}
		case exitChannel:
			return data.write(client)
		default:
			return errors.New("ADB 返回了未知终端通道")
		}
	}
}

// Run starts one loopback transport service for the collector. The bootstrap
// key is returned over the inherited stdout and the service exits on stdin EOF.
func Run(reader io.Reader, writer io.Writer) error {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer listener.Close()
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return err
	}
	key := hex.EncodeToString(secret[:])
	if err := json.NewEncoder(writer).Encode(map[string]any{
		"version": 1, "port": listener.Addr().(*net.TCPAddr).Port, "key": key,
		"com_capture":            stationuart.COMAvailable,
		"com_guarded_write":      stationuart.COMAvailable,
		"ssh_terminal":           true,
		"adb_command":            true,
		"adb_transfer":           true,
		"ssh_command":            true,
		"terminal_control":       true,
		"redfish_control":        true,
		"redfish_processor_pin":  true,
		"bmc_control":            true,
		"bmc_observe":            true,
		"home_assistant_control": true,
		// This optional capability keeps the banner inside old readers' 512-byte limit.
		"ha":                    1,
		"flash_snapshot":        true,
		"task_issue":            true,
		"task_recovery":         true,
		"external_board_driver": true,
		"maintenance_gate":      true,
		"serial_relay":          stationuart.RelayAvailable,
	}); err != nil {
		return err
	}
	go func() {
		_, _ = io.Copy(io.Discard, reader)
		_ = listener.Close()
	}()
	// Limit incomplete requests from local processes. Once authenticated, an
	// established shell counts against the collector's per-board limits instead.
	pending := make(chan struct{}, 64)
	com := &comService{open: stationuart.OpenCOM, ports: make(map[string]comAttachment)}
	sshCommand := &sshCommandService{connections: make(map[string]*sshCommandConnection)}
	adbFiles := &adbFileService{}
	for {
		client, err := listener.Accept()
		if errors.Is(err, net.ErrClosed) {
			return nil
		}
		if err != nil {
			return err
		}
		select {
		case pending <- struct{}{}:
			go func() {
				release := sync.OnceFunc(func() { <-pending })
				defer release()
				defer client.Close()
				if err := serve(client, key, release, func() (net.Conn, error) {
					return net.DialTimeout("tcp4", "127.0.0.1:5037", setupTimeout)
				}, com, sshCommand, adbFiles); err != nil {
					_ = client.SetWriteDeadline(time.Now().Add(time.Second))
					_ = (frame{errorChannel, []byte(err.Error())}).write(client)
				}
			}()
		default:
			_ = client.Close()
		}
	}
}
