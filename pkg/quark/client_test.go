package quark

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestDriveRetriesOnceWithRotatedCookie(t *testing.T) {
	var calls atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		cookie, err := req.Cookie("__puus")
		if err != nil {
			t.Error("absent cookie")
			w.WriteHeader(401)
			return
		}
		switch calls.Add(1) {
		case 1:
			if cookie.Value != "old" {
				t.Error("expected original cookie")
			}
			http.SetCookie(w, &http.Cookie{Name: "__puus", Value: "new"})
			w.WriteHeader(http.StatusUnauthorized)
		case 2:
			if cookie.Value != "new" {
				t.Error("expected fresh cookie")
			}
			_, _ = io.WriteString(w, `{"code":0,"data":{"list":[]}}`)
		default:
			t.Error("unexpected extra request")
		}
	}))
	defer s.Close()
	c := NewClient(NewCookieStore("__puus=old"), Options{DriveBaseURL: s.URL})
	if err := c.ValidateSession(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatal("did not retry with fresh cookie")
	}
}
