package tray

func (l *layout) properties(path, iface string) []property {
	empty := func(name, sig string) property { return property{name, sig, func(w *wire) { w.array(8, func() {}) }} }
	switch {
	case path == itemPath && iface == name:
		return []property{str("Id", "sparequeue"), str("Title", "SpareQueue"), str("Category", "ApplicationStatus"), str("Status", "Active"),
			num("WindowId", "u", 0), str("IconName", ""), icon(l.phase), str("IconThemePath", ""),
			str("AttentionIconName", ""), empty("AttentionIconPixmap", "a(iiay)"), str("AttentionMovieName", ""),
			str("OverlayIconName", ""), empty("OverlayIconPixmap", "a(iiay)"), num("ItemIsMenu", "b", 1),
			{"Menu", "o", func(w *wire) { w.str(menuPath) }},
			{"ToolTip", "(sa(iiay)ss)", func(w *wire) { w.align(8); w.str(""); w.array(8, func() {}); w.str("SpareQueue"); w.str("") }}}
	case path == menuPath && iface == menuIface:
		return []property{num("Version", "u", 4), str("TextDirection", "ltr"), str("Status", "normal"), {"IconThemePath", "as", func(w *wire) { w.array(4, func() {}) }}}
	}
	return nil
}

func (l *layout) respond(m message, actions chan<- Item) message {
	reply := message{kind: 2, to: m.from, reply: m.serial}
	r := m.read()
	ok := false
	switch {
	case m.iface == "org.freedesktop.DBus.Peer" && m.member == "Ping":
		ok = true
	case m.iface == "org.freedesktop.DBus.Introspectable" && m.member == "Introspect":
		reply.sig = "s"
		reply.body.str(introspection(m.path))
		ok = true
	case m.iface == propsIface:
		props := l.properties(m.path, r.str())
		if props == nil {
			break
		}
		switch m.member + " " + m.sig {
		case "GetAll s":
			reply.sig = "a{sv}"
			reply.body.properties(props)
			ok = r.end()
		case "Get ss":
			ok = getProperty(props, r.str(), &reply) && r.end()
		}
	case m.path == menuPath && m.iface == menuIface:
		ok = l.call(m, &reply, actions)
	case m.path == itemPath && m.iface == name:
		switch m.member {
		case "Activate", "SecondaryActivate", "ContextMenu", "Scroll":
			ok = true
		}
	}
	if !ok || len(reply.body) > maxBody {
		reply.kind = 3
		reply.failure = "org.freedesktop.DBus.Error.InvalidArgs"
		reply.sig = "s"
		reply.body = nil
		reply.body.str("Unsupported tray request")
	}
	return reply
}

func introspection(path string) string {
	switch path {
	case "/":
		return `<node><node name="StatusNotifierItem"/><node name="Menu"/></node>`
	case itemPath:
		return `<node><interface name="org.kde.StatusNotifierItem">
<property name="Id" type="s" access="read"/>
<property name="Title" type="s" access="read"/>
<property name="Status" type="s" access="read"/>
<property name="IconPixmap" type="a(iiay)" access="read"/>
<property name="Menu" type="o" access="read"/>
<property name="ItemIsMenu" type="b" access="read"/>
<signal name="NewIcon"/>
</interface></node>`
	case menuPath:
		return `<node><interface name="com.canonical.dbusmenu">
<method name="GetLayout"><arg type="i" direction="in"/><arg type="i" direction="in"/><arg type="as" direction="in"/><arg type="u" direction="out"/><arg type="(ia{sv}av)" direction="out"/></method>
<method name="Event"><arg type="i" direction="in"/><arg type="s" direction="in"/><arg type="v" direction="in"/><arg type="u" direction="in"/></method>
<method name="AboutToShow"><arg type="i" direction="in"/><arg type="b" direction="out"/></method>
<signal name="LayoutUpdated"><arg type="u"/><arg type="i"/></signal>
</interface></node>`
	}
	return "<node/>"
}
