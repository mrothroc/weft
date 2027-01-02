package weftlocal

import (
	"cmp"
	"container/heap"
	"slices"
)

type suggestionGraph struct{ nodes []*suggestionNode }

type suggestionNode struct {
	task        suggestionTask
	score       string
	rank        int
	candidate   bool
	deps, users []*suggestionNode
	reason      string
	selected    bool
	pending     int
}

const (
	cycleReason = "prerequisite_cycle"
	capReason   = "cap_exceeded"
)

// Tarjan's strongly connected components identify the actual cycle members.
// A dependent downstream of a cycle needs a different diagnostic.
func (g *suggestionGraph) markCycles() {
	type visit struct {
		index, low int
		active     bool
	}
	seen := map[*suggestionNode]*visit{}
	var stack []*suggestionNode
	var walk func(*suggestionNode)
	walk = func(n *suggestionNode) {
		v := &visit{len(seen), len(seen), true}
		seen[n] = v
		stack = append(stack, n)
		for _, dep := range n.deps {
			if w := seen[dep]; w == nil {
				walk(dep)
				v.low = min(v.low, seen[dep].low)
			} else if w.active {
				v.low = min(v.low, w.index)
			}
		}
		if v.low != v.index {
			return
		}
		cyclic := stack[len(stack)-1] != n || slices.Contains(n.deps, n)
		for {
			member := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			seen[member].active = false
			if cyclic {
				member.reason = cycleReason
			}
			if member == n {
				break
			}
		}
	}
	for _, n := range g.nodes {
		if seen[n] == nil {
			walk(n)
		}
	}
}

// Propagate only toward dependents. A blocked root does not prevent
// independent selection of its prerequisites.
func propagateSuggestionBlock(queue []*suggestionNode, reason string) {
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		for _, user := range n.users {
			if user.candidate && user.score != "" && user.reason == "" {
				user.reason = reason
				queue = append(queue, user)
			}
		}
	}
}

func (g *suggestionGraph) classify() {
	g.markCycles()
	var blocked []*suggestionNode
	for _, n := range g.nodes {
		if !n.candidate || n.score == "" {
			continue
		}
		if n.reason == "" {
			for _, dep := range n.deps {
				if !dep.candidate {
					n.reason = "non_candidate_prerequisite"
					break
				}
				if dep.score == "" {
					n.reason = "unscored_prerequisite"
				}
			}
		}
		if n.reason != "" {
			blocked = append(blocked, n)
		}
	}
	propagateSuggestionBlock(blocked, "blocked_prerequisite")
}

// Collect the entire unselected closure before spending a single slot.
func (n *suggestionNode) group() []*suggestionNode {
	group := []*suggestionNode{n}
	seen := map[*suggestionNode]bool{n: true}
	for i := 0; i < len(group); i++ {
		member := group[i]
		for _, dep := range member.deps {
			if dep.selected {
				continue
			}
			member.pending++
			if !seen[dep] {
				seen[dep] = true
				group = append(group, dep)
			}
		}
	}
	return group
}

// Ready members compete by their original storage rank within this group.
type readySuggestions []*suggestionNode

func (q readySuggestions) Len() int           { return len(q) }
func (q readySuggestions) Less(i, j int) bool { return q[i].rank < q[j].rank }
func (q readySuggestions) Swap(i, j int)      { q[i], q[j] = q[j], q[i] }
func (q *readySuggestions) Push(x any)        { *q = append(*q, x.(*suggestionNode)) }
func (q *readySuggestions) Pop() any {
	i := len(*q) - 1
	n := (*q)[i]
	*q = (*q)[:i]
	return n
}

func (out *releaseSuggestion) include(group []*suggestionNode) {
	var ready readySuggestions
	for _, n := range group {
		if n.pending == 0 {
			heap.Push(&ready, n)
		}
	}
	for len(ready) > 0 {
		n := heap.Pop(&ready).(*suggestionNode)
		row := suggestedTask{suggestionTask: n.task, WSJF: n.score}
		if n != group[0] {
			row.PulledInFor = group[0].task.TaskID
		}
		out.Suggested = append(out.Suggested, row)
		n.selected = true
		for _, user := range n.users {
			// Only members of the current group are waiting for ready tasks.
			if user.pending > 0 && user.reason == "" {
				user.pending--
				if user.pending == 0 {
					heap.Push(&ready, user)
				}
			}
		}
	}
}

func (g *suggestionGraph) propose(limit int) releaseSuggestion {
	out := releaseSuggestion{Cap: limit, Suggested: []suggestedTask{}, Blocked: []blockedSuggestion{}, Unscored: []suggestionTask{}}
	g.classify()
	for _, n := range g.nodes {
		if !n.candidate || n.score == "" || n.selected || n.reason != "" {
			continue
		}
		if len(out.Suggested) == limit {
			n.reason = capReason
			continue
		}
		group := n.group()
		if len(group) > limit-len(out.Suggested) {
			for _, member := range group {
				member.reason = capReason
			}
			propagateSuggestionBlock(group, capReason)
			continue
		}
		out.include(group)
	}
	for _, n := range g.nodes {
		if !n.candidate {
			continue
		}
		if n.score == "" {
			out.Unscored = append(out.Unscored, n.task)
		}
		if n.reason != "" {
			row := blockedSuggestion{suggestionTask: n.task, Reason: n.reason}
			for _, dep := range n.deps {
				if !dep.candidate || dep.score == "" || dep.reason != "" {
					row.BlockedBy = append(row.BlockedBy, dep.task.TaskID)
				}
			}
			slices.Sort(row.BlockedBy)
			row.BlockedBy = slices.Compact(row.BlockedBy)
			out.Blocked = append(out.Blocked, row)
		}
	}
	slices.SortFunc(out.Blocked, func(a, b blockedSuggestion) int { return cmp.Compare(a.TaskID, b.TaskID) })
	return out
}
