package quark_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/kuake/quarkdav/pkg/quark"
)

func TestExchangeTicketKeepsValidatedSessionWithoutProfilePayload(t *testing.T) {
	var profileCalls, listCalls int
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/account/info":
			profileCalls++
			http.SetCookie(w, &http.Cookie{Name: "__pus", Value: "pus-issued", Path: "/"})
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"success":true,"data":null,"code":"OK"}`))
		case "/account/user_login_method_info":
			_, _ = w.Write([]byte(`{"status":200,"code":0,"data":{}}`))
		case "/1/clouddrive/auth/pc/flush":
			http.SetCookie(w, &http.Cookie{Name: "__puus", Value: "puus-issued", Path: "/"})
			_, _ = w.Write([]byte(`{"status":200,"code":0,"data":{}}`))
		case "/1/clouddrive/file/sort":
			listCalls++
			if c, err := r.Cookie("__pus"); err != nil || c.Value != "pus-issued" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"status":401,"code":31001,"message":"require login [guest]"}`))
				return
			}
			_, _ = w.Write([]byte(`{"status":200,"code":0,"data":{"list":[],"total":0}}`))
		default:
			_, _ = w.Write([]byte(`{"status":200,"code":0,"data":{}}`))
		}
	}))
	defer s.Close()
	store := quark.NewCookieStore("")
	c := quark.NewClient(store, quark.Options{DriveBaseURL: s.URL, AuthBaseURL: s.URL, PanBaseURL: s.URL, AllowInsecure: true, Platform: quark.PlatformDarwin})
	acc, err := c.ExchangeTicket(context.Background(), "ticket-for-test")
	if err != nil {
		t.Fatalf("validated session was discarded because optional profile was null: %v", err)
	}
	if acc.Nickname != "" || acc.UserID != "" {
		t.Fatalf("unexpected profile from null data: %+v", acc)
	}
	if profileCalls != 1 || listCalls != 1 {
		t.Fatalf("profile calls=%d list calls=%d", profileCalls, listCalls)
	}
	if store.Get("__puus") != "puus-issued" {
		t.Fatalf("flush cookie missing: %v", store.Names())
	}
}

func TestExchangeTicketClassifiesRejectedSessionWithoutLeakingTicket(t *testing.T) {
	const ticket = "rea-sensitive-ticket-value"
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/account/info":
			http.SetCookie(w, &http.Cookie{Name: "ctoken", Value: "guest-only", Path: "/"})
			_, _ = w.Write([]byte(`{"success":true,"data":null,"code":"OK"}`))
		case "/1/clouddrive/file/sort":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"status":401,"code":31001,"message":"require login [guest]"}`))
		default:
			_, _ = w.Write([]byte(`{"status":200,"code":0,"data":{}}`))
		}
	}))
	defer s.Close()
	c := quark.NewClient(nil, quark.Options{DriveBaseURL: s.URL, AuthBaseURL: s.URL, PanBaseURL: s.URL, AllowInsecure: true, Platform: quark.PlatformDarwin})
	_, err := c.ExchangeTicket(context.Background(), ticket)
	var le *quark.LoginError
	if !errors.As(err, &le) || le.Stage != quark.LoginStageValidation {
		t.Fatalf("error = %T %v, want stage %s", err, err, quark.LoginStageValidation)
	}
	var api *quark.APIError
	if !errors.As(err, &api) || api.Code != 31001 || api.HTTPStatus != 401 {
		t.Fatalf("underlying API error = %#v, err=%v", api, err)
	}
	if strings.Contains(err.Error(), ticket) {
		t.Fatalf("login error leaked the service ticket: %v", err)
	}
}

func TestLoginErrorsExposeStageAndNumericStatus(t *testing.T) {
	t.Run("token rejected", func(t *testing.T) {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"status":50004111,"message":"token denied"}`))
		}))
		defer s.Close()
		c := quark.NewClient(nil, quark.Options{AuthBaseURL: s.URL, PanBaseURL: s.URL, DriveBaseURL: s.URL, AllowInsecure: true})
		_, err := c.StartQRLogin(context.Background())
		var le *quark.LoginError
		if !errors.As(err, &le) || le.Stage != quark.LoginStageToken || le.Status != 50004111 {
			t.Fatalf("err=%v", err)
		}
	})
}

func TestPollTransportErrorDoesNotLeakQRToken(t *testing.T) {
	const token = "rea-sensitive-qr-token-value"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":2000000,"data":{"members":{"token":"` + token + `"}}}`))
	}))
	c := quark.NewClient(nil, quark.Options{AuthBaseURL: srv.URL, PanBaseURL: srv.URL, DriveBaseURL: srv.URL, AllowInsecure: true})
	qr, err := c.StartQRLogin(context.Background())
	if err != nil {
		t.Fatalf("StartQRLogin: %v", err)
	}
	u, err := url.Parse(qr.URL)
	if err != nil || u.Query().Get("token") != token {
		t.Fatalf("test fixture QR did not carry expected token: %v", err)
	}
	srv.Close()
	_, err = c.PollQRLogin(context.Background(), qr)
	var le *quark.LoginError
	if !errors.As(err, &le) || le.Stage != quark.LoginStagePoll {
		t.Fatalf("err = %T %v, want poll stage", err, err)
	}
	if strings.Contains(err.Error(), token) {
		t.Fatalf("poll transport error leaked the QR token: %v", err)
	}
}
