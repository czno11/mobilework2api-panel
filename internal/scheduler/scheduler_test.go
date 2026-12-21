package scheduler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"mobilework2api-panel/internal/mwauth"
	"mobilework2api-panel/internal/pool"
)

func TestRenewAllCallsOAuthForNonDisabled(t *testing.T) {
	var calls int
	prefix := mwauth.DefaultOAuthPrefix
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case prefix + "/gm/oauth/code":
			calls++
			_, _ = w.Write([]byte(`{"code":200,"data":{"code":"c"}}`))
		case prefix + "/mw/auth/oauth2/token":
			_, _ = w.Write([]byte(`{"code":200,"data":{"access_token":"newtok","expires_in":172800}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	_ = json.Marshal
	p := pool.New("")
	a := mwauth.NewCredential("u1", "oldtok", time.Now().Add(30*time.Minute))
	b := mwauth.NewCredential("u2", "oldtok2", time.Now().Add(30*time.Minute))
	p.Add(a)
	p.Add(b)
	p.Disable("u2", "test")
	sch := New(Config{Pool: p, OAuth: mwauth.NewOAuthClient(mwauth.OAuthConfig{OAuthBase: srv.URL, HTTP: srv.Client()})})
	if err := sch.RunRenewNow(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("calls=%d want 1 (disabled skipped)", calls)
	}
	if a.AccessTokenValue() != "newtok" {
		t.Fatalf("token=%q", a.AccessTokenValue())
	}
}

func TestRunBackoffExitsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	sch := New(Config{Interval: time.Hour})
	done := make(chan struct{})
	go func() { sch.Run(ctx); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not exit on cancel")
	}
}

func TestRenewAllPartialFailureDoesNotFailBatch(t *testing.T) {
	prefix := mwauth.DefaultOAuthPrefix
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case prefix + "/gm/oauth/code":
			if r.Header.Get("Authorization") == "Bearer bad" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"code":401}`))
				return
			}
			_, _ = w.Write([]byte(`{"code":200,"data":{"code":"c"}}`))
		case prefix + "/mw/auth/oauth2/token":
			_, _ = w.Write([]byte(`{"code":200,"data":{"access_token":"good-new","expires_in":172800}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	p := pool.New("")
	good := mwauth.NewCredential("good", "good", time.Now().Add(30*time.Minute))
	bad := mwauth.NewCredential("bad", "bad", time.Now().Add(30*time.Minute))
	p.Add(good)
	p.Add(bad)
	sch := New(Config{Pool: p, OAuth: mwauth.NewOAuthClient(mwauth.OAuthConfig{OAuthBase: srv.URL, HTTP: srv.Client()})})
	if err := sch.RunRenewNow(context.Background()); err != nil {
		t.Fatalf("partial failure should not fail batch: %v", err)
	}
	if good.AccessTokenValue() != "good-new" {
		t.Fatalf("good token=%q", good.AccessTokenValue())
	}
	if !bad.IsDead(time.Now()) {
		t.Fatalf("bad should be marked dead")
	}
}
