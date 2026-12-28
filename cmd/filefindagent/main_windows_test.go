package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLocalOnly(t *testing.T) {
	const local = "http://wails.localhost"
	handler := localOnly(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	for _, test := range []struct {
		target, origin, site string
		code                 int
	}{
		{local + "/", "", "none", 204},
		{local + "/wails/runtime", local, "same-origin", 204},
		{local + "/assets/app.js", "", "", 204},
		{local + "/wails/runtime", "null", "", 403},
		{local + "/wails/runtime", "https://example.org", "same-origin", 403},
		{local + "/wails/runtime", "", "cross-site", 403},
		{local + ".example.org/wails/runtime", "", "", 403},
	} {
		request := httptest.NewRequest(http.MethodGet, test.target, nil)
		request.Header.Set("Origin", test.origin)
		request.Header.Set("Sec-Fetch-Site", test.site)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != test.code {
			t.Errorf("%+v: got %d", test, response.Code)
		}
		if test.code == 204 && response.Header().Get("Content-Security-Policy") == "" {
			t.Errorf("%+v: missing CSP", test)
		}
	}
}

func TestLocalPath(t *testing.T) {
	for path, valid := range map[string]bool{
		`C:\资料 2026\one, two.pdf`:      true,
		`D:\资料\abc.txt:another`:        false,
		`D:relative.txt`:               false,
		`\\server\share\a.txt`:         false,
		`\\?\D:\资料\a.pdf`:              false,
		"https://example.org/file.pdf": false,
		"file:///C:/notes.txt":         false,
		"":                             false,
	} {
		if localPath(path) != valid {
			t.Errorf("localPath(%q) != %t", path, valid)
		}
	}
}
