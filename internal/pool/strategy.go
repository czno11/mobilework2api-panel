package pool

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

const (
	WeightedRandom    = "weighted_random"
	RoundRobin        = "round_robin"
	SequentialExhaust = "sequential_exhaust"
)

// NormalizeStrategy 归一化并校验选号策略。
func NormalizeStrategy(s string) (string, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		s = WeightedRandom
	}
	switch s {
	case WeightedRandom, RoundRobin, SequentialExhaust:
		return s, nil
	default:
		return s, fmt.Errorf("strategy: %q 不是合法策略（weighted_random / round_robin / sequential_exhaust）", s)
	}
}

type scheduleCursor struct {
	Strategy string `json:"strategy"`
	UID      string `json:"uid"`
}

// SetScheduling 原子热更新策略与固定账号顺序。状态带策略标签，切换算法后忽略旧指针。
func (p *Pool) SetScheduling(strategy string, order []string) error {
	s, err := NormalizeStrategy(strategy)
	if err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.strategy = s
	p.accountOrder = append([]string(nil), order...)
	for key, cursor := range p.scheduling {
		if cursor.Strategy != p.strategy {
			delete(p.scheduling, key)
			p.dirty.Store(true)
		}
	}
	return nil
}

// Strategy 返回当前选号策略。
func (p *Pool) Strategy() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.strategyLocked()
}

func (p *Pool) strategyLocked() string {
	if p.strategy == "" {
		return WeightedRandom
	}
	return p.strategy
}

func (p *Pool) restoreSchedulingLocked(cursors map[string]scheduleCursor) {
	p.scheduling = make(map[string]scheduleCursor, len(cursors))
	for key, cursor := range cursors {
		if cursor.Strategy == RoundRobin || cursor.Strategy == SequentialExhaust {
			p.scheduling[key] = cursor
		}
	}
}

// pickOrderedLocked 接收已完成健康与在途过滤的全量候选，按固定顺序/轮询挑选。
// 调用方持 p.mu；指针按 model 隔离，并通过既有快照机制持久化。
func (p *Pool) pickOrderedLocked(cands []*entry, tried map[string]bool, model, strategy string, now time.Time) *entry {
	rank := make(map[string]int, len(p.accountOrder))
	for _, uid := range p.accountOrder {
		if _, exists := rank[uid]; !exists {
			rank[uid] = len(rank)
		}
	}
	lessUID := func(a, b string) bool {
		ar, aok := rank[a]
		br, bok := rank[b]
		if aok != bok {
			return aok
		}
		if aok {
			return ar < br
		}
		return a < b
	}
	sort.Slice(cands, func(i, j int) bool { return lessUID(cands[i].a.ID, cands[j].a.ID) })
	key := model
	cursor := p.scheduling[key]
	if cursor.Strategy != strategy {
		cursor = scheduleCursor{Strategy: strategy}
	}
	var selected *entry
	if strategy == SequentialExhaust {
		for _, e := range cands {
			if e.a.ID == cursor.UID {
				selected = e
				break
			}
		}
		if selected == nil && cursor.UID != "" {
			// 指针指向的账号不在候选（被 tried/在途占满）：从序号 > 指针的候选里取第一个。
			for _, e := range cands {
				if lessUID(cursor.UID, e.a.ID) {
					selected = e
					break
				}
			}
		}
		if selected == nil {
			selected = cands[0]
		}
		// 顺序推进：当前指针账号仍健康且未被占满时推进到下一个（只有完成当前才前进）。
		if cursor.UID != "" {
			current := p.byUID[cursor.UID]
			if current != nil && current.healthyForModel(now, model) &&
				(tried[cursor.UID] || p.inFlightFull(current)) {
				if i := indexOfUID(cands, cursor.UID); i >= 0 && i+1 < len(cands) {
					selected = cands[i+1]
				}
			}
		}
		advance := selected != nil && cursor.UID != selected.a.ID
		if advance {
			p.scheduling[key] = scheduleCursor{Strategy: strategy, UID: selected.a.ID}
		}
		return selected
	}
	// round_robin：取游标之后的第一个候选，否则回绕到第一个。
	start := 0
	if cursor.UID != "" {
		for i, e := range cands {
			if lessUID(cursor.UID, e.a.ID) {
				start = i
				break
			}
			start = (i + 1) % len(cands)
		}
	}
	selected = cands[start]
	p.scheduling[key] = scheduleCursor{Strategy: strategy, UID: selected.a.ID}
	return selected
}

func indexOfUID(cands []*entry, uid string) int {
	for i, e := range cands {
		if e.a.ID == uid {
			return i
		}
	}
	return -1
}
