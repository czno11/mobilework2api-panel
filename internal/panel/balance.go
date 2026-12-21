package panel

import (
	"context"
	"net/http"
	"sync"
	"time"

	"mobilework2api-panel/internal/mwauth"
)

const balanceCacheTTL = 30 * time.Second

type balanceEntry struct {
	tp *mwauth.TokenPoint
	at time.Time
}

func (p *Panel) fetchBalance(ctx context.Context, uid string, cred *mwauth.Credential) (*mwauth.TokenPoint, time.Time, error) {
	if cred == nil {
		return nil, time.Time{}, errCredentialNil
	}
	if p.cfg.OAuth == nil {
		return nil, time.Time{}, errOAuthUnavailable
	}
	now := time.Now()
	p.balanceMu.Lock()
	if e, ok := p.balanceCache[uid]; ok && now.Sub(e.at) < balanceCacheTTL {
		p.balanceMu.Unlock()
		return e.tp, e.at, nil
	}
	p.balanceMu.Unlock()

	callCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	tp, err := p.cfg.OAuth.FetchTokenPoint(callCtx, cred.AccessTokenValue())
	if err != nil {
		return nil, time.Time{}, err
	}
	now = time.Now()
	p.balanceMu.Lock()
	p.balanceCache[uid] = balanceEntry{tp: tp, at: now}
	p.balanceMu.Unlock()
	return tp, now, nil
}

// accountBalance GET /panel/api/accounts/{uid}/balance
func (p *Panel) accountBalance(w http.ResponseWriter, r *http.Request) {
	uid := r.PathValue("uid")
	cred := p.cfg.Pool.AuthByUID(uid)
	if cred == nil {
		writeErr(w, http.StatusNotFound, "account not found")
		return
	}
	tp, at, err := p.fetchBalance(r.Context(), uid, cred)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "查询余额失败: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, balanceResponse(uid, tp, at))
}

func balanceResponse(uid string, tp *mwauth.TokenPoint, at time.Time) map[string]any {
	out := map[string]any{
		"ok":         true,
		"uid":        uid,
		"remain":     tp.Remain,
		"total":      tp.Total,
		"fetched_at": at.Format(time.RFC3339),
	}
	if tp.Used != nil {
		out["used"] = *tp.Used
	}
	return out
}

// balances GET /panel/api/balances（批量查询，带 30s 缓存）
func (p *Panel) balances(w http.ResponseWriter, r *http.Request) {
	list := p.cfg.Pool.List()
	type item struct {
		UID       string   `json:"uid"`
		OK        bool     `json:"ok"`
		Error     string   `json:"error,omitempty"`
		Remain    float64  `json:"remain,omitempty"`
		Total     float64  `json:"total,omitempty"`
		Used      *float64 `json:"used,omitempty"`
		FetchedAt string   `json:"fetched_at,omitempty"`
	}
	items := make([]item, len(list))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, st := range list {
		items[i] = item{UID: st.UID}
		if st.Disabled {
			items[i].Error = "account disabled"
			continue
		}
		cred := p.cfg.Pool.AuthByUID(st.UID)
		if cred == nil {
			items[i].Error = "credential unavailable"
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(idx int, uid string, cred *mwauth.Credential) {
			defer wg.Done()
			defer func() { <-sem }()
			tp, at, err := p.fetchBalance(r.Context(), uid, cred)
			it := &items[idx]
			if err != nil {
				it.Error = err.Error()
				return
			}
			it.OK = true
			it.Remain = tp.Remain
			it.Total = tp.Total
			it.Used = tp.Used
			it.FetchedAt = at.Format(time.RFC3339)
		}(i, st.UID, cred)
	}
	wg.Wait()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "items": items})
}
