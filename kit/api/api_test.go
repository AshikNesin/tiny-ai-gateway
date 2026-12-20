package api

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOKAndErrorWriteTheShellEnvelope(t *testing.T) {
	rec := httptest.NewRecorder()
	OK(rec, http.StatusCreated, map[string]int{"id": 7})
	if rec.Code != 201 || rec.Body.String() != `{"data":{"id":7},"success":true}`+"\n" {
		t.Fatalf("OK wrote %d %q", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("content type %q", rec.Header().Get("Content-Type"))
	}

	rec = httptest.NewRecorder()
	Fail(rec, http.StatusUnauthorized, CodeSessionInvalid, "Sign in again.")
	want := `{"error":{"code":"SESSION_INVALID","message":"Sign in again."},"success":false}` + "\n"
	if rec.Code != 401 || rec.Body.String() != want {
		t.Fatalf("Error wrote %d %q", rec.Code, rec.Body.String())
	}
}

func TestDecode(t *testing.T) {
	type in struct {
		Title string `json:"title"`
	}
	req := func(body string) *http.Request {
		return httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	}

	var v in
	if err := Decode(req(`{"title":"milk"}`), &v); err != nil || v.Title != "milk" {
		t.Fatalf("got %+v, %v", v, err)
	}
	v = in{Title: "kept"}
	if err := Decode(req("  "), &v); err != nil || v.Title != "kept" {
		t.Fatalf("empty body: got %+v, %v", v, err)
	}
	if err := Decode(req(`{"titel":"typo"}`), &v); err == nil {
		t.Fatal("unknown field accepted")
	}
	big := `{"title":"` + strings.Repeat("x", MaxBodyBytes) + `"}`
	if err := Decode(req(big), &v); !errors.Is(err, ErrBodyTooLarge) {
		t.Fatalf("big body: err = %v", err)
	}
}

func TestSameOrigin(t *testing.T) {
	cases := []struct {
		method, site, origin string
		want                 bool
	}{
		{http.MethodGet, "cross-site", "", true},
		{http.MethodPost, "same-origin", "", true},
		{http.MethodPost, "cross-site", "", false},
		{http.MethodPost, "same-site", "", false},
		{http.MethodPost, "", "http://example.com", true},
		{http.MethodPost, "", "http://evil.test", false},
		{http.MethodPost, "", "", true},
	}
	for _, c := range cases {
		r := httptest.NewRequest(c.method, "http://example.com/api/v1/todos", nil)
		if c.site != "" {
			r.Header.Set("Sec-Fetch-Site", c.site)
		}
		if c.origin != "" {
			r.Header.Set("Origin", c.origin)
		}
		if got := SameOrigin(r); got != c.want {
			t.Errorf("%s site=%q origin=%q: got %v, want %v", c.method, c.site, c.origin, got, c.want)
		}
	}
}

func TestParseMatchesGrootParseBody(t *testing.T) {
	type in struct {
		Title string `json:"title"`
	}
	post := func(body string) *http.Request {
		return httptest.NewRequest("POST", "/", strings.NewReader(body))
	}
	var v in
	if err := Parse(post(`{"title":"a","extra":1}`), &v); err != nil || v.Title != "a" {
		t.Fatalf("unknown field: %v %+v", err, v)
	}
	cases := map[string]string{
		`{"title":`:   `400 VALIDATION_ERROR Invalid JSON body <nil>`,
		`{"title":5}`: `400 VALIDATION_ERROR Validation failed map[title:[Invalid input: expected string, received number]]`,
	}
	for body, want := range cases {
		var e *Error
		if !errors.As(Parse(post(body), &v), &e) {
			t.Fatalf("%s: no *Error", body)
		}
		if got := fmt.Sprintf("%d %s %s %v", e.Status, e.Code, e.Message, e.Details); got != want {
			t.Errorf("%s: got %q want %q", body, got, want)
		}
	}
}

func TestTimeIsJavaScriptISO(t *testing.T) {
	var at Time
	if err := at.Scan(int64(1767323045007)); err != nil {
		t.Fatal(err)
	}
	b, _ := at.MarshalJSON()
	if string(b) != `"2026-01-02T03:04:05.007Z"` {
		t.Fatalf("got %s", b)
	}
}
