package tray

import (
	"reflect"
)

type layout struct {
	root           Item
	index          map[uint32]Item
	last           []Item
	phase          string
	revision, next uint32
}

func (l *layout) update(v View) bool {
	items := menu(v)
	if reflect.DeepEqual(items, l.last) {
		return false
	}
	l.last = items
	l.phase = "inactive"
	if v.Local != nil {
		l.phase = v.Local.Phase
	}
	if v.HubProblem {
		l.phase = "problem"
	}
	l.revision++
	// Keep IDs stable while time labels change. Never recycle one for a
	// different operation, even if a stale menu is still open on the bar.
	old := map[[3]string]uint32{}
	key := func(i Item) [3]string { return [3]string{i.Action, i.Value, i.Label} }
	for id, x := range l.index {
		old[key(x)] = id
	}
	l.index = make(map[uint32]Item)
	var number func(Item) Item
	number = func(i Item) Item {
		i.id = old[key(i)]
		if i.id == 0 {
			l.next++
			i.id = l.next
		}
		children := i.Children
		i.Children = nil
		for _, child := range children {
			if len(l.index) >= 1000 {
				break
			}
			i.Children = append(i.Children, number(child))
		}
		l.index[i.id] = i
		return i
	}
	l.root = Item{}
	for _, item := range items {
		l.root.Children = append(l.root.Children, number(item))
	}
	l.index[0] = l.root
	return true
}

type property struct {
	name, sig string
	put       func(*wire)
}

func str(name, value string) property         { return property{name, "s", func(w *wire) { w.str(value) }} }
func num(name, sig string, n uint32) property { return property{name, sig, func(w *wire) { w.u(n) }} }
func bit(b bool) uint32 {
	if b {
		return 1
	}
	return 0
}

func (w *wire) properties(props []property) {
	w.array(8, func() {
		for _, p := range props {
			w.align(8)
			w.str(p.name)
			w.sig(p.sig)
			p.put(w)
		}
	})
}

func (i Item) properties() []property {
	if i.id == 0 {
		return []property{str("children-display", "submenu")}
	}
	p := []property{str("label", i.Label), num("enabled", "b", bit(i.Action != "" || len(i.Children) > 0)), num("visible", "b", 1)}
	if len(i.Children) > 0 {
		p = append(p, str("children-display", "submenu"))
	}
	if i.Toggle {
		p = append(p, str("toggle-type", "checkmark"), num("toggle-state", "i", bit(i.Checked)))
	}
	return p
}

const nodeSig = "(ia{sv}av)"

func (w *wire) node(i Item, depth int32) {
	w.align(8)
	w.u(i.id)
	w.properties(i.properties())
	w.array(1, func() {
		if depth == 0 {
			return
		}
		for _, child := range i.Children {
			w.sig(nodeSig)
			w.node(child, depth-1)
		}
	})
}

func (r *reader) ids() []uint32 {
	n := int(r.u())
	if n%4 != 0 || n > 4096 {
		r.bad = true
		return nil
	}
	ids := make([]uint32, n/4)
	for i := range ids {
		ids[i] = r.u()
	}
	return ids
}
func (r *reader) event() (uint32, string) {
	id, event := r.u(), r.str()
	switch r.sig() {
	case "s":
		r.str()
	case "b", "u", "i":
		r.u()
	case "y":
		r.one()
	default:
		r.bad = true
	}
	r.u()
	return id, event
}

func (l *layout) call(req message, reply *message, actions chan<- Item) bool {
	r, w := req.read(), &reply.body
	switch req.member + " " + req.sig {
	case "GetLayout iias":
		id, depth := r.u(), int32(r.u())
		r.take(int(r.u()))
		item, ok := l.index[id]
		if !ok || depth < -1 {
			return false
		}
		reply.sig = "u" + nodeSig
		w.u(l.revision)
		w.node(item, depth)
	case "GetGroupProperties aias":
		ids := r.ids()
		r.take(int(r.u()))
		if len(ids) == 0 {
			for id := range l.index {
				ids = append(ids, id)
			}
		}
		reply.sig = "a(ia{sv})"
		w.array(8, func() {
			for _, id := range ids {
				if item, ok := l.index[id]; ok {
					w.align(8)
					w.u(id)
					w.properties(item.properties())
				}
			}
		})
	case "GetProperty is":
		item, ok := l.index[r.u()]
		if !ok || !getProperty(item.properties(), r.str(), reply) {
			return false
		}
	case "AboutToShow i":
		r.u()
		reply.sig = "b"
		w.u(0)
	case "AboutToShowGroup ai":
		r.ids()
		reply.sig = "aiai"
		w.u(0)
		w.u(0)
	case "Event isvu", "EventGroup a(isvu)":
		group := req.member == "EventGroup"
		if group {
			n := int(r.u())
			r.align(8)
			if n != len(r.b)-r.i {
				return false
			}
		}
		var pending []Item
		var failed []uint32
		for n := 0; n < 128 && !r.bad; n++ {
			if group {
				if r.end() {
					break
				}
				r.align(8)
			}
			id, event := r.event()
			item, ok := l.index[id]
			if !ok {
				if group {
					failed = append(failed, id)
				}
			} else if event == "clicked" && item.Action != "" {
				pending = append(pending, item)
			}
			if !group {
				break
			}
		}
		if !r.end() {
			return false
		}
		for _, item := range pending {
			select {
			case actions <- item:
			default:
				if !group {
					return false
				}
				failed = append(failed, item.id)
			}
		}
		if group {
			reply.sig = "ai"
			w.array(4, func() {
				for _, id := range failed {
					w.u(id)
				}
			})
		}
	default:
		return false
	}
	return r.end()
}

func getProperty(props []property, name string, reply *message) bool {
	for _, p := range props {
		if p.name == name {
			reply.sig = "v"
			reply.body.sig(p.sig)
			p.put(&reply.body)
			return true
		}
	}
	return false
}
