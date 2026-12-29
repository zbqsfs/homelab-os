package projection

import (
	"cmp"
	"encoding/json"
)

type graph struct {
	Nodes []Node `json:"nodes"`
	Edges []Edge `json:"edges"`
}

func (g *graph) read(raw json.RawMessage) error {
	var x graph
	if decode(raw, &x) != nil || x.Nodes == nil || len(x.Nodes) > 1024 || len(x.Edges) > 2048 {
		return errInvalid
	}
	ids := map[string]bool{}
	for i, item := range x.Nodes {
		if !idPattern.MatchString(item.ID) || ids[item.ID] || !idPattern.MatchString(item.Kind) || safeText(item.Name) == "" {
			return errInvalid
		}
		ids[item.ID] = true
		// Declarations can name hosts but cannot assert current status or measured values.
		x.Nodes[i] = Node{ID: item.ID, Name: safeText(item.Name), Kind: item.Kind, Model: safeText(item.Model), ParentID: item.ParentID, Status: "unknown"}
		if item.ParentID != "" {
			x.Edges = append(x.Edges, Edge{From: item.ParentID, To: item.ID, Kind: "contains"})
		}
	}
	links := map[string][]string{}
	for i, e := range x.Edges {
		if !ids[e.From] || !ids[e.To] || !idPattern.MatchString(e.Kind) || reachable(links, e.To, e.From) {
			return errInvalid
		}
		links[e.From] = append(links[e.From], e.To)
		x.Edges[i].Source = "site"
		x.Edges[i].Basis = "declared"
	}
	*g = x
	return nil
}

func reachable(links map[string][]string, start, target string) bool {
	seen := map[string]bool{}
	queue := []string{start}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		if current == target {
			return true
		}
		if !seen[current] {
			queue = append(queue, links[current]...)
			seen[current] = true
		}
	}
	return false
}

func (v *View) link(from, to, kind, src, basis string) {
	if from != "" {
		v.Edges = append(v.Edges, Edge{From: from, To: to, Kind: kind, Source: src, Basis: basis})
	}
}

func (v *View) mergeGraph(site graph) {
	nodes := map[string]int{}
	for i, n := range v.Nodes {
		nodes[n.ID] = i
	}
	for _, n := range site.Nodes {
		if i, ok := nodes[n.ID]; ok {
			v.Nodes[i].Model = cmp.Or(v.Nodes[i].Model, n.Model)
			continue
		}
		nodes[n.ID] = len(v.Nodes)
		v.Nodes = append(v.Nodes, n)
	}
	for i := range v.Nodes {
		v.Nodes[i].ParentID = ""
	}
	// Dynamic edges take precedence. A static edge cannot introduce a cycle
	// in a later snapshot or claim a different live parent with the same role.
	links := map[string][]string{}
	present := map[[2]string]bool{}
	dynamic := map[[2]string]bool{}
	merged := []Edge{}
	for _, e := range append(v.Edges, site.Edges...) {
		if _, ok := nodes[e.From]; !ok {
			continue
		}
		i, ok := nodes[e.To]
		if !ok {
			continue
		}
		if present[[2]string{e.From, e.To}] || (e.Source == "site" && (dynamic[[2]string{e.To, e.Kind}] || reachable(links, e.To, e.From))) {
			continue
		}
		links[e.From] = append(links[e.From], e.To)
		present[[2]string{e.From, e.To}] = true
		if e.Source != "site" {
			dynamic[[2]string{e.To, e.Kind}] = true
		}
		merged = append(merged, e)
		if v.Nodes[i].ParentID == "" {
			v.Nodes[i].ParentID = e.From
		}
	}
	v.Edges = merged
}
