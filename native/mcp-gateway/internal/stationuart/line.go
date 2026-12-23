package stationuart

import (
	"context"
	"errors"
	"io"
	"runtime"
)

// Line owns exactly one input stream. On Unix each write uses a separately
// opened write-only descriptor with device checks. Windows shares its one
// exclusive handle and drains cancelled operations before allowing a reopen.
type Line struct {
	request CaptureRequest
	capture *Capture
	com     GuardedCOMPort
}

func Discover(directory string, preferred []string) ([]Port, error) {
	if runtime.GOOS == "windows" {
		return windowsEnumerate()
	}
	return linuxSnapshot(directory, preferred)
}

func Attached(directory string, port Port) bool {
	if runtime.GOOS == "windows" {
		ports, e := windowsEnumerate()
		if e == nil {
			for _, candidate := range ports {
				if candidate == port {
					return true
				}
			}
		}
		return false
	}
	ok, e := linuxMatch(directory, port.Key, port.Identity)
	return e == nil && ok
}

func OpenLine(port Port, settings CaptureRequest) (*Line, error) {
	settings.Path, settings.Identity = port.Device, port.Identity
	l := &Line{request: settings}
	if runtime.GOOS == "windows" {
		handle, e := OpenCOM(port.Device)
		if e != nil {
			return nil, e
		}
		com, ok := handle.(GuardedCOMPort)
		if !ok {
			handle.Close()
			return nil, ErrCOMUnsupported
		}
		if e = com.Configure(settings); e != nil {
			com.Close()
			return nil, e
		}
		l.com = com
	} else {
		capture, e := OpenCapture(settings)
		if e != nil {
			return nil, e
		}
		l.capture = capture
	}
	return l, nil
}

func (l *Line) Read(p []byte, stop <-chan struct{}) (int, bool, error) {
	if l.com == nil {
		return l.capture.Read(p, stop)
	}
	select {
	case <-stop:
		return 0, false, io.EOF
	default:
	}
	n, e := l.com.Read(p)
	return n, n == 0 && e == nil, e
}

func (l *Line) Write(ctx context.Context, p []byte, guards WriteGuards) (int, error) {
	if l.com == nil {
		return WriteGuarded(ctx, l.request.Path, l.request.Identity, p, guards)
	}
	if guards.BeforeOpen == nil || guards.BeforeWrite == nil {
		return 0, ErrWriteGuardsRequired
	}
	if e := guards.BeforeOpen(ctx); e != nil {
		return 0, e
	}
	if guards.Bytewise {
		for i := range p {
			n, err := l.com.WriteGuarded(ctx, p[i:i+1], func(c context.Context, off int) error {
				return guards.BeforeWrite(c, i+off)
			})
			if err != nil {
				return i + n, err
			}
			if n != 1 {
				return i, io.ErrShortWrite
			}
		}
		return len(p), nil
	}
	return l.com.WriteGuarded(ctx, p, guards.BeforeWrite)
}
func (l *Line) Close() {
	if l.com != nil {
		l.com.Close()
	} else {
		l.capture.Close()
	}
}

func Links(facts LinkEvidence) BoardLinks { return projectLinks(facts) }

func SelectIdentity(e IdentityEvidence) BoardIdentity { return chooseIdentity(e) }

func Archive(e ArchiveEvidence) string { return chooseAttachmentArchive(e) }

func Reconcile(previous, next []Port, stopped map[string]bool) ([]AttachmentDecision, error) {
	endpoints := func(p Port) *AttachmentEndpoint { return &AttachmentEndpoint{Device: p.Device, Identity: &p.Identity} }
	obs := make([]AttachmentObservation, 0, len(next)+len(previous))
	index := map[string]int{}
	for _, p := range previous {
		if _, ok := index[p.Key]; ok {
			return nil, errors.New("duplicate previous UART")
		}
		index[p.Key] = len(obs)
		obs = append(obs, AttachmentObservation{Key: p.Key, Existing: endpoints(p), Stopped: stopped[p.Key]})
	}
	for _, p := range next {
		i, ok := index[p.Key]
		if !ok {
			i = len(obs)
			index[p.Key] = i
			obs = append(obs, AttachmentObservation{Key: p.Key})
		}
		if obs[i].Found != nil {
			return nil, errors.New("duplicate UART")
		}
		obs[i].Found = endpoints(p)
	}
	return reconcileAttachments(obs), nil
}
