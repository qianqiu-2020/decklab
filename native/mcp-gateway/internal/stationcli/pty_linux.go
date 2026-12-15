package stationcli

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationapi"
	"golang.org/x/sys/unix"
)

func init() {
	commands["pty"] = command{"Expose a live station session as a local Linux pseudo-terminal until interrupted", []option{
		{"--sid", "text", false, "serial", "", "serial or an existing SSH/ADB session ID"},
		{"--write", "flag", false, "", "", "forward input under the selected grant, without taking control"},
	}}
	streams["pty"] = servePTY
}

// The only terminal configured here is the new, private pseudo-terminal.
// Keeping the slave open lets a local client disconnect and reopen the path
// without changing the remote session or losing the master's file handle.
func openPTY() (*os.File, *os.File, error) {
	const flags = unix.O_RDWR | unix.O_NOCTTY | unix.O_CLOEXEC | unix.O_NONBLOCK
	fd, err := unix.Open("/dev/ptmx", flags, 0)
	if err != nil {
		return nil, nil, err
	}
	master := os.NewFile(uintptr(fd), "ptmx")
	var slave *os.File
	ready := false
	defer func() {
		if !ready {
			master.Close()
			if slave != nil {
				slave.Close()
			}
		}
	}()
	index, err := unix.IoctlGetInt(fd, unix.TIOCGPTN)
	if err != nil {
		return nil, nil, err
	}
	path := fmt.Sprintf("/dev/pts/%d", index)
	if err := unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
		return nil, nil, err
	}
	port, err := unix.Open(path, flags|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, nil, err
	}
	slave = os.NewFile(uintptr(port), path)
	if err := unix.Fchmod(port, 0600); err != nil {
		return nil, nil, err
	}
	tc, err := unix.IoctlGetTermios(port, unix.TCGETS)
	if err != nil {
		return nil, nil, err
	}
	tc.Iflag, tc.Oflag, tc.Lflag = 0, 0, 0
	tc.Cflag &^= unix.CSIZE | unix.PARENB
	tc.Cflag |= unix.CS8 | unix.CREAD | unix.CLOCAL
	tc.Cc[unix.VMIN], tc.Cc[unix.VTIME] = 1, 0
	if err = unix.IoctlSetTermios(port, unix.TCSETS, tc); err != nil {
		return nil, nil, err
	}
	ready = true
	return master, slave, nil
}

func servePTY(parent context.Context, o options, api *stationapi.Session, a stationapi.Attachment, output io.Writer) error {
	sid := o["sid"]
	if sid != "serial" && !shellID.MatchString(sid) {
		return errors.New("expected serial or an existing SSH/ADB session ID")
	}
	if a.Connection == "" || a.Row["alive"] != true {
		return errors.New("the selected attachment is offline")
	}
	// Discard history, including any prompts and credentials that predate
	// this listener. Pin both directions to this exact connection.
	head, _, err := api.Packet(parent, a, sid, 0, fields{"window": "tail", "max_bytes": 1, "wait_seconds": 0})
	if err != nil {
		return err
	}
	offset, ok := head["off"].(json.Number)
	off, e := offset.Int64()
	if !ok || e != nil || head["alive"] != true {
		return errors.New("terminal is not live")
	}
	master, slave, err := openPTY()
	if err != nil {
		return err
	}
	defer slave.Close()
	defer master.Close()
	write := o.has("write")
	event := fields{"ok": true, "path": slave.Name(), "sid": sid, "key": a.Key, "serial": a.Serial, "forward_input": write}
	if err := json.NewEncoder(output).Encode(a.WithSelection(event)); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	done := make(chan error, 2)
	slaveFD := int(slave.Fd())
	go func() { done <- readPTY(ctx, api, a, sid, master, slaveFD, write) }()
	go func() { done <- feedPTY(ctx, api, a, sid, off, master, slaveFD) }()
	select {
	case err = <-done:
	case <-parent.Done():
		master.Close()
		<-done
	}
	cancel()
	master.Close()
	<-done
	return err
}

// Applications can change the shared slave's terminal settings after open.
// Refuse local echo in both directions to avoid a feedback loop.
func checkPTYEcho(slave int) error {
	tc, err := unix.IoctlGetTermios(slave, unix.TCGETS)
	if err != nil {
		return err
	}
	if tc.Lflag&(unix.ECHO|unix.ECHONL) != 0 {
		return errors.New("disable local tty echo on the virtual serial port")
	}
	return nil
}

func readPTY(ctx context.Context, api *stationapi.Session, a stationapi.Attachment, sid string, master *os.File, slave int, write bool) error {
	buf := make([]byte, 32768)
	for {
		n, err := master.Read(buf)
		if err != nil {
			return err
		}
		if !write || n == 0 {
			continue
		}
		if err := checkPTYEcho(slave); err != nil {
			return err
		}
		data := fields{"sid": sid}
		if utf8.Valid(buf[:n]) {
			data["data"] = string(buf[:n])
		} else {
			data["data_b64"] = base64.StdEncoding.EncodeToString(buf[:n])
		}
		reply, err := api.Post(ctx, a, "/api/session-send", data)
		if err != nil {
			return fmt.Errorf("terminal input not confirmed, inspect the original session before retrying: %w", err)
		}
		count, ok := reply["written"].(json.Number)
		written, err := count.Int64()
		if !ok || err != nil || written != int64(n) {
			return errors.New("terminal input not fully confirmed")
		}
	}
}

func feedPTY(ctx context.Context, api *stationapi.Session, a stationapi.Attachment, sid string, off int64, master *os.File, slave int) error {
	for {
		row, b, err := api.Packet(ctx, a, sid, off, fields{"window": "page", "max_bytes": 65536, "wait_seconds": 2})
		if err != nil {
			return err
		}
		next, err := row["off"].(json.Number).Int64()
		if err != nil || row["gap"] != false || next-off != int64(len(b)) {
			return errors.New("terminal output gap, inspect the original session")
		}
		off = next
		if len(b) > 0 {
			if err := checkPTYEcho(slave); err != nil {
				return err
			}
			if err := master.SetWriteDeadline(time.Now().Add(15 * time.Second)); err != nil {
				return err
			}
			if _, err := master.Write(b); err != nil {
				return err
			}
		}
		if row["alive"] != true && row["more"] != true {
			return errors.New("original terminal disconnected")
		}
	}
}
