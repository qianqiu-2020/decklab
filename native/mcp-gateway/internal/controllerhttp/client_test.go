package controllerhttp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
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
