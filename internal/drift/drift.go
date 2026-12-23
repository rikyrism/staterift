package drift

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

const (
	Modified = "modified"
	Deleted  = "deleted"

	Absent    = "(none)"
	Sensitive = "(sensitive)"
)

type Finding struct {
	Address string            `json:"address"`
	Type    string            `json:"type"`
	Kind    string            `json:"kind"`
	Changes []Change          `json:"changes,omitempty"`
	IDs     map[string]string `json:"-"`
}

type Change struct {
	Path   string `json:"path"`
	Before string `json:"before"`
	After  string `json:"after"`
}

type plan struct {
	ResourceDrift []struct {
		Address string `json:"address"`
		Type    string `json:"type"`
		Change  struct {
			Actions         []string `json:"actions"`
			Before          any      `json:"before"`
			After           any      `json:"after"`
			BeforeSensitive any      `json:"before_sensitive"`
			AfterSensitive  any      `json:"after_sensitive"`
		} `json:"change"`
	} `json:"resource_drift"`
}

var idKeys = []string{"id", "arn", "name", "bucket"}

const mergedTags = "tags_all"

func Parse(planJSON []byte) ([]Finding, error) {
	var p plan
	if err := json.Unmarshal(planJSON, &p); err != nil {
		return nil, fmt.Errorf("parse plan json: %w", err)
	}
	var out []Finding
	for _, r := range p.ResourceDrift {
		f := Finding{Address: r.Address, Type: r.Type, Kind: Modified, IDs: ids(r.Change.Before, r.Change.BeforeSensitive)}
		if slices.Contains(r.Change.Actions, "delete") {
			f.Kind = Deleted
		} else {
			f.Changes = diff(r.Change.Before, r.Change.After, r.Change.BeforeSensitive, r.Change.AfterSensitive)
			if len(f.Changes) == 0 {
				continue
			}
		}
		out = append(out, f)
	}
	return out, nil
}

func ids(v, sens any) map[string]string {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	sm, _ := sens.(map[string]any)
	out := map[string]string{}
	for _, k := range idKeys {
		if sens == true || sm[k] == true {
			continue
		}
		if s, ok := m[k].(string); ok && s != "" {
			out[k] = s
		}
	}
	return out
}

func diff(before, after, beforeSens, afterSens any) []Change {
	b := map[string]leaf{}
	a := map[string]leaf{}
	flatten("", before, beforeSens, false, b)
	flatten("", after, afterSens, false, a)
	var out []Change
	for p, bv := range b {
		av, ok := a[p]
		if !ok {
			out = append(out, Change{Path: p, Before: bv.show(), After: Absent})
		} else if bv.raw != av.raw {
			bv.sensitive = bv.sensitive || av.sensitive
			av.sensitive = bv.sensitive
			out = append(out, Change{Path: p, Before: bv.show(), After: av.show()})
		}
	}
	for p, av := range a {
		if _, ok := b[p]; !ok {
			out = append(out, Change{Path: p, Before: Absent, After: av.show()})
		}
	}
	slices.SortFunc(out, func(x, y Change) int { return strings.Compare(x.Path, y.Path) })
	own := slices.DeleteFunc(slices.Clone(out), func(c Change) bool {
		return c.Path == mergedTags || strings.HasPrefix(c.Path, mergedTags+".")
	})
	if len(own) > 0 {
		return own
	}
	return out
}

type leaf struct {
	raw       string
	sensitive bool
}

func (l leaf) show() string {
	if l.sensitive {
		return Sensitive
	}
	return l.raw
}

func flatten(prefix string, v, sens any, masked bool, out map[string]leaf) {
	masked = masked || sens == true
	switch t := v.(type) {
	case map[string]any:
		sm, _ := sens.(map[string]any)
		for k, child := range t {
			flatten(join(prefix, k), child, sm[k], masked, out)
		}
	case []any:
		sl, _ := sens.([]any)
		for i, child := range t {
			var cs any
			if i < len(sl) {
				cs = sl[i]
			}
			flatten(prefix+"["+strconv.Itoa(i)+"]", child, cs, masked, out)
		}
	case nil:
	case string:
		out[prefix] = leaf{raw: t, sensitive: masked}
	default:
		raw, _ := json.Marshal(t)
		out[prefix] = leaf{raw: string(raw), sensitive: masked}
	}
}

func join(prefix, k string) string {
	if prefix == "" {
		return k
	}
	return prefix + "." + k
}
