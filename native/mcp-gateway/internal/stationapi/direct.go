package stationapi

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"strconv"
	"strings"
	"time"
)

// InProcess uses the same API handler as the network listener, including
// credential resolution and response filtering. There is no secondary HTTP
// listener, privilege-bearing server credential, redirect or fallback.
func InProcess(h http.Handler) *Server {
	s := newServer("http://localhost", time.Hour)
	s.client.Transport = direct{h}
	return s
}

type direct struct{ h http.Handler }
type response struct {
	headers  http.Header
	code     int
	data     bytes.Buffer
	overflow bool
}

func (w *response) Header() http.Header { return w.headers }
func (w *response) WriteHeader(status int) {
	if w.code == 0 {
		w.code = status
	}
}
func (w *response) Write(data []byte) (int, error) {
	w.WriteHeader(200)
	if w.data.Len()+len(data) > 32<<20 {
		w.overflow = true
		return 0, io.ErrShortBuffer
	}
	return w.data.Write(data)
}
func (d direct) RoundTrip(r *http.Request) (out *http.Response, err error) {
	if r.Body != nil {
		defer r.Body.Close()
	}
	if d.h == nil || r.URL.Host != "localhost" || r.URL.Scheme != "http" || !strings.HasPrefix(r.URL.Path, "/api/") && !(r.Method == "GET" && r.URL.Path == "/healthz") || r.URL.Path == "/api/session-events" {
		return nil, errors.New("invalid embedded station route")
	}
	if e := r.Context().Err(); e != nil {
		return nil, e
	}
	defer func() {
		if v := recover(); v != nil {
			if v != http.ErrAbortHandler {
				panic(v)
			}
			out, err = nil, io.ErrUnexpectedEOF
		}
	}()
	req := r.Clone(r.Context())
	req.RequestURI = req.URL.RequestURI()
	req.URL.Scheme, req.URL.Host = "", ""
	w := &response{headers: http.Header{}}
	if trace := httptrace.ContextClientTrace(req.Context()); trace != nil && trace.GotConn != nil {
		trace.GotConn(httptrace.GotConnInfo{})
	}
	d.h.ServeHTTP(w, req)
	if w.overflow || w.code == 0 {
		return nil, io.ErrUnexpectedEOF
	}
	if size := w.headers.Get("Content-Length"); size != "" && size != strconv.Itoa(w.data.Len()) {
		return nil, io.ErrUnexpectedEOF
	}
	return &http.Response{StatusCode: w.code, Header: w.headers, Body: io.NopCloser(&w.data), ContentLength: int64(w.data.Len()), Request: r}, nil
}

// PlanSession uses a new in-process client per plan. Its handler supplies
// the original authenticated request, including a browser cookie if present.
// This client's lease cache cannot be shared with any other request.
func PlanSession(h http.Handler, maintainer bool, caller string) *Session {
	api := InProcess(h)
	api.cli = true
	actor := "web"
	if maintainer {
		actor = "decklab-mcp"
	}
	s := api.Session("", actor, caller)
	s.CaseMaintainer = maintainer
	return s
}
