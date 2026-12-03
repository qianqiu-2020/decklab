package controllerhttp

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

func TestObjectRequiresUTF8(t *testing.T) {
	const object = `{"state":"Off"}`
	utf16 := []byte{0xff, 0xfe}
	for index := 0; index < len(object); index++ {
		utf16 = append(utf16, object[index], 0)
	}
	cases := []struct {
		name  string
		body  []byte
		valid bool
	}{
		{"plain", []byte(object), true},
		{"with BOM", []byte("\xef\xbb\xbf" + object), true},
		{"UTF-16", utf16, false},
		{"malformed UTF-8", []byte("{\"state\":\"\xff\"}"), false},
	}
	for _, example := range cases {
		t.Run(example.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write(example.body)
			}))
			defer server.Close()
			client, err := New(server.URL, "")
			if err != nil {
				t.Fatal(err)
			}
			body, err := client.Object(context.Background(), http.MethodGet, "/", nil, "")
			if example.valid && (err != nil || body["state"] != "Off") {
				t.Fatalf("valid object rejected: %v, %v", body, err)
			}
			if !example.valid && err == nil {
				t.Fatalf("invalid encoding accepted: %v", body)
			}
		})
	}
}

func TestProviderIdleTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer server.Close()
	client, err := NewWithIdleTimeout(server.URL, "", 25*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	response, err := client.Request(ctx, http.MethodGet, "/", nil, "")
	if response != nil {
		_ = response.Body.Close()
	}
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("expected provider idle deadline, got %v", err)
	}
}
