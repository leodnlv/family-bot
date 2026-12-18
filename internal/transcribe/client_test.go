package transcribe

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTranscribe(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/inference" {
			t.Errorf("path = %s", r.URL.Path)
		}
		f, hdr, err := r.FormFile("file")
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(f)
		if hdr.Filename != "voice.oga" || string(data) != "OGGDATA" {
			t.Errorf("file = %s %q", hdr.Filename, data)
		}
		if r.FormValue("response_format") != "json" {
			t.Errorf("response_format = %q", r.FormValue("response_format"))
		}
		w.Write([]byte(`{"text":"  Привет,\n напомни   купить молоко \n"}`))
	}))
	defer srv.Close()

	got, err := New(srv.URL+"/").Transcribe(context.Background(), "voice.oga", strings.NewReader("OGGDATA"))
	if err != nil {
		t.Fatal(err)
	}
	if want := "Привет, напомни купить молоко"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestTranscribeErrors(t *testing.T) {
	cases := map[string]struct {
		status int
		body   string
		want   string
	}{
		"json error":   {http.StatusOK, `{"error":"failed to read audio"}`, "failed to read audio"},
		"non-json 500": {http.StatusInternalServerError, "boom", "status 500: boom"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			_, err := New(srv.URL).Transcribe(context.Background(), "a.oga", strings.NewReader("x"))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestClean(t *testing.T) {
	cases := map[string]string{
		" [BLANK_AUDIO] ":         "",
		"(музыка)":                "",
		"[Music] (applause)":      "",
		"  ":                      "",
		"Купи хлеб [smacks lips]": "Купи хлеб [smacks lips]",
		"Позвони маме\n в пятницу ": "Позвони маме в пятницу",
	}
	for in, want := range cases {
		if got := clean(in); got != want {
			t.Errorf("clean(%q) = %q, want %q", in, got, want)
		}
	}
}
