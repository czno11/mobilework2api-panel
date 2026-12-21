package pool

import (
	"sort"
	"time"
)

// ModelLockRow 单个模型的锁池画像。
type ModelLockRow struct {
	Model         string    `json:"model"`
	Total         int       `json:"total"`
	Servable      int       `json:"servable"`
	Locked        int       `json:"locked"`
	State         string    `json:"state"`
	UnlockAt      time.Time `json:"unlock_at"`
	FullyUnlockAt time.Time `json:"fully_unlock_at"`
	Reason        string    `json:"reason,omitempty"`
}

// ModelLockView 汇总当前所有有未过期模型级冷却的模型，按不可用优先排序。
func (p *Pool) ModelLockView() []ModelLockRow {
	p.mu.RLock()
	defer p.mu.RUnlock()
	now := time.Now()
	type agg struct {
		locked   int
		unlockAt time.Time
		fullyAt  time.Time
		reason   string
	}
	rows := make(map[string]*agg)
	routable := 0
	for _, e := range p.byUID {
		if e.disabled || e.paused {
			continue
		}
		routable++
		for model, mc := range e.modelCooldowns {
			if mc.AuditOnly || mc.Until.IsZero() || !now.Before(mc.Until) {
				continue
			}
			a := rows[model]
			if a == nil {
				a = &agg{}
				rows[model] = a
			}
			a.locked++
			if a.unlockAt.IsZero() || mc.Until.Before(a.unlockAt) {
				a.unlockAt = mc.Until
				a.reason = mc.Reason
			}
			if a.fullyAt.IsZero() || mc.Until.After(a.fullyAt) {
				a.fullyAt = mc.Until
			}
		}
	}
	if len(rows) == 0 {
		return nil
	}
	out := make([]ModelLockRow, 0, len(rows))
	for model, a := range rows {
		row := ModelLockRow{
			Model:         model,
			Total:         routable,
			Locked:        a.locked,
			UnlockAt:      a.unlockAt,
			FullyUnlockAt: a.fullyAt,
			Reason:        a.reason,
		}
		for _, e := range p.byUID {
			if e.healthyForModel(now, model) && !p.inFlightFull(e) {
				row.Servable++
			}
		}
		switch {
		case row.Servable > 0:
			row.State = "partial"
		case row.Locked >= row.Total:
			row.State = "locked"
		default:
			row.State = "starved"
		}
		out = append(out, row)
	}
	rank := func(state string) int {
		switch state {
		case "locked":
			return 0
		case "starved":
			return 1
		default:
			return 2
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if ri, rj := rank(out[i].State), rank(out[j].State); ri != rj {
			return ri < rj
		}
		return out[i].Model < out[j].Model
	})
	return out
}
