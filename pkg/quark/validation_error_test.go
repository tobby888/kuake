package quark

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestValidateSessionExplainsUnusableSuccessfulResponseWithoutValues(t *testing.T) {
	cases := []struct {
		name, body, shape string
	}{
		{"missing data", `{"status":200,"code":0,"message":"OK"}`, "absent"},
		{"null data", `{"status":200,"code":0,"message":"OK","data":null}`, "null"},
		{"missing list", `{"status":200,"code":0,"message":"OK","data":{"detail":"SENSITIVE-RESPONSE-VALUE"}}`, "object(detail) without list"},
		{"null list", `{"status":200,"code":0,"message":"OK","data":{"list":null}}`, "object(list) with null list"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			client := NewClient(NewCookieStore("__kuus=k; __uus=u"), Options{DriveBaseURL: srv.URL})
			err := client.ValidateSession(context.Background())
			var diagnosis *SessionValidationError
			if !errors.As(err, &diagnosis) {
				t.Fatalf("error = %T %v, want *SessionValidationError", err, err)
			}
			if diagnosis.HTTPStatus != 200 || diagnosis.Status != 200 || diagnosis.Code != 0 || diagnosis.DataShape != tc.shape {
				t.Fatalf("diagnosis = %#v", diagnosis)
			}
			if strings.Contains(err.Error(), "SENSITIVE") {
				t.Fatalf("diagnosis leaked a response value: %v", err)
			}
		})
	}
}

func TestValidateSessionAcceptsSuccessfulEmptyDirectoryList(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":200,"code":0,"message":"OK","data":{"list":[],"total":0}}`))
	}))
	defer srv.Close()
	client := NewClient(NewCookieStore("__kuus=k; __uus=u"), Options{DriveBaseURL: srv.URL})
	if err := client.ValidateSession(context.Background()); err != nil {
		t.Fatalf("valid empty directory rejected: %v", err)
	}
}

func TestValidateSessionPreservesRejectedAPIStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"status":401,"code":31001,"message":"require login"}`))
	}))
	defer srv.Close()
	client := NewClient(NewCookieStore("__kuus=k; __uus=u"), Options{DriveBaseURL: srv.URL})
	err := client.ValidateSession(context.Background())
	var api *APIError
	if !errors.As(err, &api) || api.HTTPStatus != 401 || api.Code != 31001 {
		t.Fatalf("error = %T %v, want APIError 401/31001", err, err)
	}
}
