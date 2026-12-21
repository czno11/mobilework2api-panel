// Package mwauth 管理 mobilework 凭证的解析、原子写回、链式续期，以及
// 账密 / 短信验证码登录（含 tianai 滑块破解）。
package mwauth

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Credential 一个 mobilework 账号凭证。
//
// 落盘格式（auths/mw-<id>.json）：
//
//	{"auth":{"accessToken":"...","obtainedAt":1730000000000,"expiresAt":1730172800000},
//	 "account":{"id":"user1","loginType":"password","label":"可选展示名"}}
//
// 同时兼容桌面端 report-token.json 形态（顶层 token/accessToken + accessTokenExpiresAt），
// 写回时只合并更新 token/accessTokenExpiresAt/savedAt，保留其余元数据。
type Credential struct {
	AccessToken string
	ObtainedAt  int64 // Unix 毫秒
	ExpiresAt   int64 // Unix 毫秒；0 = 未知（不主动续期）
	ID          string
	LoginType   string // password | sms
	Label       string
	FilePath    string

	mu          sync.Mutex
	renewMu     sync.Mutex
	deadUntil   time.Time
	lastRefresh time.Time
	desktop     bool // 原始文件为桌面 report-token.json 形态
}

// CredentialInfo 对外展示的凭证摘要（不含 token 明文）。
type CredentialInfo struct {
	ID         string `json:"id"`
	LoginType  string `json:"login_type,omitempty"`
	Label      string `json:"label,omitempty"`
	ObtainedAt int64  `json:"obtained_at,omitempty"`
	ExpiresAt  int64  `json:"expires_at,omitempty"`
	FilePath   string `json:"file_path,omitempty"`
}

// Info 返回不含 token 的凭证摘要。
func (a *Credential) Info() CredentialInfo {
	a.mu.Lock()
	defer a.mu.Unlock()
	return CredentialInfo{ID: a.ID, LoginType: a.LoginType, Label: a.Label,
		ObtainedAt: a.ObtainedAt, ExpiresAt: a.ExpiresAt, FilePath: a.FilePath}
}

// IDValue 账号标识（用户名或手机号）。
func (a *Credential) IDValue() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.ID
}

// AccessTokenValue 加锁读取当前 accessToken。
func (a *Credential) AccessTokenValue() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.AccessToken
}

// ExpiresAtValue 加锁读取过期时刻（毫秒）。
func (a *Credential) ExpiresAtValue() int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.ExpiresAt
}

// NeedsRenew 距过期不足 margin 时返回 true；无过期信息（ExpiresAt<=0）不主动续期。
func (a *Credential) NeedsRenew(now time.Time, margin time.Duration) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ExpiresAt <= 0 || strings.TrimSpace(a.AccessToken) == "" {
		return false
	}
	return now.Add(margin).UnixMilli() >= a.ExpiresAt
}

// IsDead 当前是否处于判死冷却窗口。
func (a *Credential) IsDead(now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return !a.deadUntil.IsZero() && now.Before(a.deadUntil)
}

// markDead 进入判死冷却窗口（30min）。
func (a *Credential) markDead(now time.Time) {
	a.mu.Lock()
	a.deadUntil = now.Add(tokenDeadCooldown)
	a.mu.Unlock()
}

// clearDead 清除判死标记（续期成功后调用）。
func (a *Credential) clearDead() {
	a.mu.Lock()
	a.deadUntil = time.Time{}
	a.mu.Unlock()
}

// Lock/Unlock 供同进程其他包在一致性快照期间加锁（与逐步迁移兼容）。
func (a *Credential) Lock()   { a.mu.Lock() }
func (a *Credential) Unlock() { a.mu.Unlock() }

// SetFilePath 设置落盘路径。
func (a *Credential) SetFilePath(p string) { a.FilePath = p }

// Parse 解析凭证 JSON（新嵌套形或桌面 report-token.json 扁平形）。
func Parse(raw []byte) (*Credential, error) {
	var root map[string]json.RawMessage
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, fmt.Errorf("storage_parse_error: %w", err)
	}
	a := &Credential{}
	if _, ok := root["auth"]; ok {
		var n struct {
			Auth struct {
				AccessToken string `json:"accessToken"`
				ObtainedAt  int64  `json:"obtainedAt"`
				ExpiresAt   int64  `json:"expiresAt"`
			} `json:"auth"`
			Account struct {
				ID        string `json:"id"`
				LoginType string `json:"loginType"`
				Label     string `json:"label"`
			} `json:"account"`
		}
		if err := json.Unmarshal(raw, &n); err != nil {
			return nil, fmt.Errorf("storage_parse_error: %w", err)
		}
		a.AccessToken = strings.TrimSpace(n.Auth.AccessToken)
		a.ObtainedAt = n.Auth.ObtainedAt
		a.ExpiresAt = n.Auth.ExpiresAt
		a.ID = n.Account.ID
		a.LoginType = n.Account.LoginType
		a.Label = n.Account.Label
	} else {
		a.desktop = true
		var f struct {
			Token                string `json:"token"`
			AccessToken          string `json:"accessToken"`
			AccessTokenExpiresAt int64  `json:"accessTokenExpiresAt"`
			ExpiresAt            int64  `json:"expiresAt"`
			ObtainedAt           int64  `json:"obtainedAt"`
			SavedAt              int64  `json:"savedAt"`
		}
		if err := json.Unmarshal(raw, &f); err != nil {
			return nil, fmt.Errorf("storage_parse_error: %w", err)
		}
		a.AccessToken = strings.TrimSpace(f.Token)
		if a.AccessToken == "" {
			a.AccessToken = strings.TrimSpace(f.AccessToken)
		}
		a.ExpiresAt = pickExpiryMs(f.AccessTokenExpiresAt, f.ExpiresAt)
		if f.ObtainedAt > 0 {
			a.ObtainedAt = normMs(f.ObtainedAt)
		} else if f.SavedAt > 0 {
			a.ObtainedAt = normMs(f.SavedAt)
		}
	}
	if a.AccessToken == "" {
		return nil, errors.New("parse_error: missing accessToken")
	}
	return a, nil
}

// pickExpiryMs 优先取 accessTokenExpiresAt，其次 expiresAt；毫秒/秒自动识别。
func pickExpiryMs(primary, secondary int64) int64 {
	if primary > 0 {
		return normMs(primary)
	}
	if secondary > 0 {
		return normMs(secondary)
	}
	return 0
}

// normMs 大于 1e12 视为毫秒，否则视为秒并换算成毫秒。
func normMs(v int64) int64 {
	if v <= 0 {
		return 0
	}
	if v > 1e12 {
		return v
	}
	return v * 1000
}

// SaveAtomic 原子写回（tmp + rename，0600）。桌面形态保留未知元数据字段；
// 新形态写标准嵌套结构。
func (a *Credential) SaveAtomic() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if strings.TrimSpace(a.AccessToken) == "" {
		return fmt.Errorf("save refused: empty accessToken (id=%s)", a.ID)
	}
	if a.FilePath == "" {
		return errors.New("no FilePath set")
	}
	var raw []byte
	var err error
	if a.desktop {
		doc := map[string]any{}
		if old, rerr := os.ReadFile(a.FilePath); rerr == nil {
			_ = json.Unmarshal(old, &doc)
		}
		nowMs := time.Now().UnixMilli()
		doc["token"] = a.AccessToken
		doc["accessTokenExpiresAt"] = a.ExpiresAt
		doc["savedAt"] = nowMs
		raw, err = json.MarshalIndent(doc, "", "  ")
	} else {
		doc := map[string]any{
			"auth": map[string]any{
				"accessToken": a.AccessToken,
				"obtainedAt":  a.ObtainedAt,
				"expiresAt":   a.ExpiresAt,
			},
			"account": map[string]any{
				"id":        a.ID,
				"loginType": a.LoginType,
				"label":     a.Label,
			},
		}
		raw, err = json.MarshalIndent(doc, "", "  ")
	}
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(a.FilePath), 0o700); err != nil {
		return err
	}
	tmp := a.FilePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		msg := fmt.Sprintf("写入 %s 失败: %v", tmp, err)
		if errors.Is(err, fs.ErrPermission) {
			msg += "（检查 auths 目录写权限）"
		}
		return errors.New(msg)
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, a.FilePath)
}

// SaveCreates 写入新凭证文件 auths/mw-<id>.json（id 做安全文件名处理由调用方保证）。
func (a *Credential) SaveCreates(dir string) error {
	a.mu.Lock()
	id := a.ID
	a.mu.Unlock()
	if dir != "" {
		a.FilePath = filepath.Join(dir, "mw-"+id+".json")
	}
	return a.SaveAtomic()
}

// LoadDir 扫描 auth_dir：mw-*.json 为主，兼容 mobilework-*.json。
func LoadDir(dir string) ([]*Credential, error) {
	out := []*Credential{}
	for _, pattern := range []string{"mw-*.json", "mobilework-*.json", "report-token.json"} {
		files, err := filepath.Glob(filepath.Join(dir, pattern))
		if err != nil {
			return nil, err
		}
		sort.Strings(files)
		for _, f := range files {
			raw, err := os.ReadFile(f)
			if err != nil {
				continue
			}
			a, err := Parse(raw)
			if err != nil {
				continue
			}
			a.FilePath = f
			if a.ID == "" {
				a.ID = strings.TrimSuffix(filepath.Base(f), ".json")
			}
			out = append(out, a)
		}
	}
	return out, nil
}

// ResetCredentialForTest 构造内存凭证（测试辅助）。
func NewCredential(id, token string, expiresAt time.Time) *Credential {
	now := time.Now()
	return &Credential{ID: id, AccessToken: token, ObtainedAt: now.UnixMilli(), ExpiresAt: expiresAt.UnixMilli()}
}
