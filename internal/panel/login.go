package panel

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"mobilework2api-panel/internal/mwauth"
)

const loginSessionTTL = 15 * time.Minute

type smsLoginSession struct {
	phone     string
	state     json.RawMessage
	expiresAt time.Time
}

type simLoginSession struct {
	phone     string
	state     string
	expiresAt time.Time
}

type loginState struct {
	mu  sync.Mutex
	sms map[string]smsLoginSession
	sim map[string]simLoginSession
}

func newLoginState() *loginState {
	return &loginState{sms: map[string]smsLoginSession{}, sim: map[string]simLoginSession{}}
}

func (l *loginState) cleanup(now time.Time) {
	for k, v := range l.sms {
		if now.After(v.expiresAt) {
			delete(l.sms, k)
		}
	}
	for k, v := range l.sim {
		if now.After(v.expiresAt) {
			delete(l.sim, k)
		}
	}
}

func randomLoginID() string {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return hex.EncodeToString([]byte(time.Now().Format("150405.000000")))
	}
	return hex.EncodeToString(b)
}

func safeAccountID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for _, c := range id {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' || c == '@' {
			continue
		}
		return false
	}
	return true
}

func (p *Panel) ensureLogin() {
	if p.logins == nil {
		p.logins = newLoginState()
	}
}

func (p *Panel) oauthReady(w http.ResponseWriter) bool {
	if p.cfg.OAuth == nil {
		writeErr(w, http.StatusNotImplemented, "oauth client not available")
		return false
	}
	if strings.TrimSpace(p.cfg.AuthDir) == "" {
		writeErr(w, http.StatusNotImplemented, "auth_dir not configured")
		return false
	}
	return true
}

func (p *Panel) saveLoginCredential(ctx context.Context, cred *mwauth.Credential) error {
	if cred == nil {
		return errCredentialNil
	}
	if !safeAccountID(cred.ID) {
		return errInvalidID
	}
	// 尝试查询用户信息填充展示名（失败不影响登录）。
	if info, err := p.cfg.OAuth.FetchUserInfo(ctx, cred.AccessTokenValue()); err == nil && info != nil {
		if strings.TrimSpace(info.RealName) != "" {
			cred.Label = strings.TrimSpace(info.RealName)
		} else if strings.TrimSpace(info.UserName) != "" {
			cred.Label = strings.TrimSpace(info.UserName)
		}
	}
	if err := cred.SaveCreates(p.cfg.AuthDir); err != nil {
		return err
	}
	p.cfg.Pool.Add(cred)
	return nil
}

type simpleError string

func (e simpleError) Error() string { return string(e) }

var (
	errCredentialNil    = simpleError("empty credential")
	errInvalidID        = simpleError("invalid account id")
	errOAuthUnavailable = simpleError("oauth client not available")
)

// loginPassword 账密登录：POST {user, password}
func (p *Panel) loginPassword(w http.ResponseWriter, r *http.Request) {
	if !p.oauthReady(w) {
		return
	}
	var req struct {
		User     string `json:"user"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	cred, err := p.cfg.OAuth.PasswordLogin(r.Context(), strings.TrimSpace(req.User), req.Password)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "登录失败: "+err.Error())
		return
	}
	if err := p.saveLoginCredential(r.Context(), cred); err != nil {
		writeErr(w, http.StatusInternalServerError, "保存凭证失败: "+err.Error())
		return
	}
	log.Printf("panel: 账密登录成功 uid=%s", cred.ID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "uid": cred.ID, "expires_at": cred.ExpiresAtValue()})
}

// loginSMSSend 发送短信验证码：POST {phone} → {ok, login_id}
func (p *Panel) loginSMSSend(w http.ResponseWriter, r *http.Request) {
	if !p.oauthReady(w) {
		return
	}
	var req struct {
		Phone string `json:"phone"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Phone) == "" {
		writeErr(w, http.StatusBadRequest, "phone is required")
		return
	}
	phone := strings.TrimSpace(req.Phone)
	state, err := p.cfg.OAuth.SMSSend(r.Context(), phone)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "发送验证码失败: "+err.Error())
		return
	}
	p.ensureLogin()
	p.logins.mu.Lock()
	p.logins.cleanup(time.Now())
	id := randomLoginID()
	p.logins.sms[id] = smsLoginSession{phone: phone, state: state, expiresAt: time.Now().Add(loginSessionTTL)}
	p.logins.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "login_id": id})
}

// loginSMSVerify 校验短信验证码并登录：POST {login_id, code}
func (p *Panel) loginSMSVerify(w http.ResponseWriter, r *http.Request) {
	if !p.oauthReady(w) {
		return
	}
	var req struct {
		LoginID string `json:"login_id"`
		Code    string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	p.ensureLogin()
	p.logins.mu.Lock()
	p.logins.cleanup(time.Now())
	sess, ok := p.logins.sms[req.LoginID]
	p.logins.mu.Unlock()
	if !ok {
		writeErr(w, http.StatusBadRequest, "验证码会话不存在或已过期，请重新获取")
		return
	}
	cred, err := p.cfg.OAuth.SMSVerify(r.Context(), sess.phone, sess.state, strings.TrimSpace(req.Code))
	if err != nil {
		writeErr(w, http.StatusBadGateway, "短信登录失败: "+err.Error())
		return
	}
	if err := p.saveLoginCredential(r.Context(), cred); err != nil {
		writeErr(w, http.StatusInternalServerError, "保存凭证失败: "+err.Error())
		return
	}
	p.logins.mu.Lock()
	delete(p.logins.sms, req.LoginID)
	p.logins.mu.Unlock()
	log.Printf("panel: 短信登录成功 uid=%s", cred.ID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "uid": cred.ID, "expires_at": cred.ExpiresAtValue()})
}

// loginSIMStart 发起手机 SIM 授权推送：POST {phone} → {ok, login_id}
func (p *Panel) loginSIMStart(w http.ResponseWriter, r *http.Request) {
	if !p.oauthReady(w) {
		return
	}
	var req struct {
		Phone string `json:"phone"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Phone) == "" {
		writeErr(w, http.StatusBadRequest, "phone is required")
		return
	}
	phone := strings.TrimSpace(req.Phone)
	state, err := p.cfg.OAuth.SIMStart(r.Context(), phone)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "发起授权失败: "+err.Error())
		return
	}
	p.ensureLogin()
	p.logins.mu.Lock()
	p.logins.cleanup(time.Now())
	id := randomLoginID()
	p.logins.sim[id] = simLoginSession{phone: phone, state: state, expiresAt: time.Now().Add(loginSessionTTL)}
	p.logins.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "login_id": id})
}

// loginSIMResult 轮询 SIM 授权结果：POST {login_id} → {ok, done, pending?, uid?}
func (p *Panel) loginSIMResult(w http.ResponseWriter, r *http.Request) {
	if !p.oauthReady(w) {
		return
	}
	var req struct {
		LoginID string `json:"login_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	p.ensureLogin()
	p.logins.mu.Lock()
	p.logins.cleanup(time.Now())
	sess, ok := p.logins.sim[req.LoginID]
	p.logins.mu.Unlock()
	if !ok {
		writeErr(w, http.StatusBadRequest, "授权会话不存在或已过期，请重新发起")
		return
	}
	cred, pending, err := p.cfg.OAuth.SIMResult(r.Context(), sess.phone, sess.state)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "查询授权结果失败: "+err.Error())
		return
	}
	if pending || cred == nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "done": false})
		return
	}
	if err := p.saveLoginCredential(r.Context(), cred); err != nil {
		writeErr(w, http.StatusInternalServerError, "保存凭证失败: "+err.Error())
		return
	}
	p.logins.mu.Lock()
	delete(p.logins.sim, req.LoginID)
	p.logins.mu.Unlock()
	log.Printf("panel: SIM 登录成功 uid=%s", cred.ID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "done": true, "uid": cred.ID, "expires_at": cred.ExpiresAtValue()})
}

// accountsRescan 重新扫描 auth_dir 并对齐账号池。
func (p *Panel) accountsRescan(w http.ResponseWriter, r *http.Request) {
	if strings.TrimSpace(p.cfg.AuthDir) == "" {
		writeErr(w, http.StatusNotImplemented, "auth_dir not configured")
		return
	}
	list, err := mwauth.LoadDir(p.cfg.AuthDir)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "扫描凭证目录失败: "+err.Error())
		return
	}
	p.cfg.Pool.SyncToDir(list)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "accounts": len(list)})
}

// accountRenew 手动触发单账号链式续期。
func (p *Panel) accountRenew(w http.ResponseWriter, r *http.Request) {
	if p.cfg.OAuth == nil {
		writeErr(w, http.StatusNotImplemented, "oauth client not available")
		return
	}
	uid := r.PathValue("uid")
	cred := p.cfg.Pool.AuthByUID(uid)
	if cred == nil {
		writeErr(w, http.StatusNotFound, "account not found")
		return
	}
	if _, err := cred.ForceRenew(r.Context(), p.cfg.OAuth); err != nil {
		writeErr(w, http.StatusBadGateway, "续期失败: "+err.Error())
		return
	}
	log.Printf("panel: 手动续期成功 uid=%s", uid)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "expires_at": cred.ExpiresAtValue()})
}

// importAccount POST /panel/api/accounts/import {token, id?, label?}
func (p *Panel) importAccount(w http.ResponseWriter, r *http.Request) {
	if !p.oauthReady(w) {
		return
	}
	var req struct {
		Token string `json:"token"`
		ID    string `json:"id"`
		Label string `json:"label"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	token := strings.TrimSpace(req.Token)
	if token == "" {
		writeErr(w, http.StatusBadRequest, "token is required")
		return
	}
	id := strings.TrimSpace(req.ID)
	label := strings.TrimSpace(req.Label)
	// 尽量用 userinfo 识别账号；失败时要求提供 id。
	if info, err := p.cfg.OAuth.FetchUserInfo(r.Context(), token); err == nil && info != nil {
		if id == "" {
			if strings.TrimSpace(info.UserName) != "" {
				id = strings.TrimSpace(info.UserName)
			} else if strings.TrimSpace(info.PhoneNumber) != "" {
				id = strings.TrimSpace(info.PhoneNumber)
			}
		}
		if label == "" {
			if strings.TrimSpace(info.RealName) != "" {
				label = strings.TrimSpace(info.RealName)
			} else if strings.TrimSpace(info.UserName) != "" {
				label = strings.TrimSpace(info.UserName)
			}
		}
	}
	if id == "" {
		writeErr(w, http.StatusBadRequest, "无法识别账号（userinfo 失败且未提供 id）")
		return
	}
	cred, err := mwauth.CredentialFromToken(token, id, "token", label)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if !safeAccountID(cred.ID) {
		writeErr(w, http.StatusBadRequest, "非法账号 ID")
		return
	}
	if err := cred.SaveCreates(p.cfg.AuthDir); err != nil {
		writeErr(w, http.StatusInternalServerError, "保存凭证失败: "+err.Error())
		return
	}
	p.cfg.Pool.Add(cred)
	log.Printf("panel: Token 导入成功 uid=%s", cred.ID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "uid": cred.ID, "expires_at": cred.ExpiresAtValue()})
}
