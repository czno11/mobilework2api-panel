package mwauth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestFetchTokenPoint(t *testing.T) {
	var gotAuth, gotPath string
	mux := http.NewServeMux()
	mux.HandleFunc("POST /mw2yunxi/api/tokensmgr/api/tokensCheck/getRemainTokenPoint", func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		if r.Header.Get("X-MW-Version") != DefaultMWVersion {
			t.Errorf("missing X-MW-Version")
		}
		_, _ = w.Write([]byte(`{"code":200,"msg":"执行成功","data":{"totaltokenPoint":3000.0,"usedTokenPoint":null,"remianTokenPoint":2954.4701}}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := NewOAuthClient(OAuthConfig{OAuthBase: srv.URL, HTTP: srv.Client()})
	tp, err := c.FetchTokenPoint(context.Background(), "Bearer tok")
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/mw2yunxi/api/tokensmgr/api/tokensCheck/getRemainTokenPoint" || gotAuth != "Bearer tok" {
		t.Fatalf("path=%q auth=%q", gotPath, gotAuth)
	}
	if tp.Remain != 2954.4701 || tp.Total != 3000 || tp.Used == nil || *tp.Used != 45.5299 {
		b, _ := json.Marshal(tp)
		t.Fatalf("tp=%s", b)
	}
}

func TestFetchTokenPointUnavailable(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /mw2yunxi/api/tokensmgr/api/tokensCheck/getRemainTokenPoint", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":200,"data":{"totaltokenPoint":0}}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := NewOAuthClient(OAuthConfig{OAuthBase: srv.URL, HTTP: srv.Client()})
	if _, err := c.FetchTokenPoint(context.Background(), "tok"); !errors.Is(err, ErrTokenPointUnavailable) {
		t.Fatalf("err=%v want ErrTokenPointUnavailable", err)
	}
}
