package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

func TestListenerTokenLimit(t *testing.T) {
	tokens := newListenerTokens()
	expires := time.Now().Add(time.Hour).UnixMilli()
	for i := 0; i < maxListenerTokens; i++ {
		if !tokens.add(authTokenHash(i), expires) {
			t.Fatalf("token %d rejected before limit", i)
		}
	}
	if tokens.add(authTokenHash(maxListenerTokens), expires) {
		t.Fatal("token accepted after reaching the limit")
	}
}

func authTokenHash(i int) string {
	return "token-" + strconv.Itoa(i)
}

func TestDisconnectRevokesListenToken(t *testing.T) {
	srv := newTestServer(t)
	admin := setupAdmin(t, srv)
	rec := postJSON(t, srv, "/api/admin/play-password", map[string]string{"password": "listenpass"}, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("play password status = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = postJSON(t, srv, "/api/listen/auth", map[string]string{"password": "listenpass"}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("listen auth status = %d body=%s", rec.Code, rec.Body.String())
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("listen cookie missing")
	}
	listenCookie := cookies[0]

	rec = postJSON(t, srv, "/api/listen/ping", map[string]string{"mode": "live", "tabId": "tab-0123456789"}, listenCookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("ping status = %d body=%s", rec.Code, rec.Body.String())
	}
	var ping struct {
		Me Listener `json:"me"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &ping); err != nil {
		t.Fatal(err)
	}
	if ping.Me.ID == "" {
		t.Fatal("listener id missing")
	}

	rec = postJSON(t, srv, "/api/admin/listeners/"+ping.Me.ID+"/disconnect", map[string]string{}, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("disconnect status = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = postJSON(t, srv, "/api/listen/ping", map[string]string{"mode": "live", "tabId": "tab-0123456789"}, listenCookie)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("ping after disconnect = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestHistoryRequiresListenPassword(t *testing.T) {
	srv := newTestServer(t)
	admin := setupAdmin(t, srv)
	rec := postJSON(t, srv, "/api/admin/play-password", map[string]string{"password": "listenpass"}, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("play password status = %d body=%s", rec.Code, rec.Body.String())
	}
	req := httptest.NewRequest(http.MethodGet, "/api/history", nil)
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("history without password = %d", rec.Code)
	}
}
