package qbittorrent

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
)

type authLoginCookieJar struct{}

func (authLoginCookieJar) SetCookies(*url.URL, []*http.Cookie) {}

func (authLoginCookieJar) Cookies(u *url.URL) []*http.Cookie {
	if u.Path == "/api/v2/auth/login" {
		return nil
	}

	panic("LoginCtx checked cookies before posting auth/login")
}

type postBasicCookieJar struct{}

func (postBasicCookieJar) SetCookies(*url.URL, []*http.Cookie) {}

func (postBasicCookieJar) Cookies(u *url.URL) []*http.Cookie {
	if u.Path == "/api/v2/transfer/info" {
		return nil
	}

	panic("postBasicCtx checked session cookies before posting")
}

func TestClient_LoginDoesNotRequireExistingCookie(t *testing.T) {
	requests := 0

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++

		if r.URL.Path != "/api/v2/auth/login" {
			t.Errorf("path = %q, want /api/v2/auth/login", r.URL.Path)
		}

		http.SetCookie(w, &http.Cookie{Name: "SID", Value: "test-session"})
		_, _ = w.Write([]byte("Ok."))
	}))
	defer server.Close()

	client := NewClient(Config{
		Host:     server.URL,
		Username: "admin",
		Password: "password",
	})
	client.http.Jar = authLoginCookieJar{}

	defer func() {
		if recovered := recover(); recovered != nil {
			t.Fatalf("LoginCtx() panicked: %v", recovered)
		}
	}()

	if err := client.LoginCtx(context.Background()); err != nil {
		t.Fatalf("LoginCtx() error = %v", err)
	}

	if requests != 1 {
		t.Fatalf("requests = %d, want 1", requests)
	}
}

func TestClient_PostBasicDoesNotCheckCookies(t *testing.T) {
	requests := 0

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++

		if r.URL.Path != "/api/v2/transfer/info" {
			t.Errorf("path = %q, want /api/v2/transfer/info", r.URL.Path)
		}

		_, _ = w.Write([]byte("Ok."))
	}))
	defer server.Close()

	client := NewClient(Config{
		Host:     server.URL,
		Username: "admin",
		Password: "password",
	})
	client.http.Jar = postBasicCookieJar{}

	defer func() {
		if recovered := recover(); recovered != nil {
			t.Fatalf("postBasicCtx() checked cookies: %v", recovered)
		}
	}()

	resp, err := client.postBasicCtx(context.Background(), "transfer/info", nil)
	if err != nil {
		t.Fatalf("postBasicCtx() error = %v", err)
	}
	defer drainAndClose(resp)

	if requests != 1 {
		t.Fatalf("requests = %d, want 1", requests)
	}
}

type qbt52Login struct {
	password string

	mu       sync.Mutex
	sessions map[string]bool
	issued   int
}

func newQbt52Login(password string) *qbt52Login {
	return &qbt52Login{password: password, sessions: map[string]bool{}}
}

func (q *qbt52Login) hasSession(r *http.Request) bool {
	cookie, err := r.Cookie("SID")
	return err == nil && q.sessions[cookie.Value]
}

func (q *qbt52Login) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v2/auth/login", func(w http.ResponseWriter, r *http.Request) {
		q.mu.Lock()
		defer q.mu.Unlock()
		if q.hasSession(r) {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.FormValue("password") != q.password {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		q.issued++
		sid := "session-" + strconv.Itoa(q.issued)
		q.sessions[sid] = true
		http.SetCookie(w, &http.Cookie{Name: "SID", Value: sid, Path: "/"})
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /api/v2/app/version", func(w http.ResponseWriter, r *http.Request) {
		q.mu.Lock()
		defer q.mu.Unlock()
		if !q.hasSession(r) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte("v5.2.4"))
	})
	return mux
}

func newLoginTestClient(t *testing.T, handler http.Handler, password string) *Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return NewClient(Config{Host: server.URL, Username: "admin", Password: password, RetryAttempts: 1})
}

func TestLoginCtx_qBittorrent52RepeatLoginKeepsTheSession(t *testing.T) {
	qbt := newQbt52Login("secret")
	client := newLoginTestClient(t, qbt.handler(), "secret")
	ctx := t.Context()

	if err := client.LoginCtx(ctx); err != nil {
		t.Fatalf("first LoginCtx() error = %v", err)
	}
	if err := client.LoginCtx(ctx); err != nil {
		t.Fatalf("second LoginCtx() error = %v", err)
	}

	version, err := client.GetAppVersionCtx(ctx)
	if err != nil {
		t.Fatalf("GetAppVersionCtx() after the second login error = %v", err)
	}
	if version != "v5.2.4" {
		t.Errorf("GetAppVersionCtx() = %q, want v5.2.4", version)
	}
	if qbt.issued != 1 {
		t.Errorf("sessions issued = %d, want 1", qbt.issued)
	}
}

func TestLoginCtx_qBittorrent52BareNoContentWithoutASessionIsBadCredentials(t *testing.T) {
	client := newLoginTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "" {
			t.Errorf("login sent cookies %q, want none", r.Header.Get("Cookie"))
		}
		w.WriteHeader(http.StatusNoContent)
	}), "secret")

	if err := client.LoginCtx(t.Context()); !errors.Is(err, ErrBadCredentials) {
		t.Fatalf("LoginCtx() error = %v, want ErrBadCredentials", err)
	}
}

func TestLoginCtx_qBittorrent52WrongPasswordIsBadCredentials(t *testing.T) {
	client := newLoginTestClient(t, newQbt52Login("secret").handler(), "wrong")

	err := client.LoginCtx(t.Context())
	if !errors.Is(err, ErrBadCredentials) {
		t.Fatalf("LoginCtx() error = %v, want ErrBadCredentials", err)
	}
	if !strings.Contains(err.Error(), "status code: 401") {
		t.Errorf("LoginCtx() error = %q, want it to name status code: 401", err)
	}
}

func TestLoginCtx_qBittorrent51Answers(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		body    string
		cookie  bool
		wantErr error
	}{
		{name: "new session", status: http.StatusOK, body: "Ok.", cookie: true},
		{name: "existing session", status: http.StatusOK, body: "Ok."},
		{name: "wrong password", status: http.StatusOK, body: "Fails.", wantErr: ErrBadCredentials},
		{name: "banned", status: http.StatusForbidden, body: "Your IP address has been banned", wantErr: ErrIPBanned},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := newLoginTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tt.cookie {
					http.SetCookie(w, &http.Cookie{Name: "SID", Value: "session-1", Path: "/"})
				}
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			}), "secret")

			err := client.LoginCtx(t.Context())
			if tt.wantErr == nil && err != nil {
				t.Fatalf("LoginCtx() error = %v, want nil", err)
			}
			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Fatalf("LoginCtx() error = %v, want %v", err, tt.wantErr)
			}
		})
	}
}
