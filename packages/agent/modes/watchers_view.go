package modes

import (
	"context"
	"strings"

	"terva.sh/terva/packages/agent/ctrlproto"
	"terva.sh/terva/packages/agent/extproto"
	"terva.sh/terva/packages/i18n"
)

// watchersSurface is the daemon's pane of a session's watchers
// (workspace_session_watchers.go).
const watchersSurface = "watchers"

// slashWatchers shows the session's watchers, or cancels one:
//
//	/watchers              list them
//	/watchers cancel <id>  stop one and remove its files
func (i *Interactive) slashWatchers(parts []string) {
	if i.cfg.Carrier == nil {
		i.setStatusErr(i18n.T("watchers are unavailable in this mode"))
		return
	}
	ctx, sess := context.Background(), i.carrierSession()
	if len(parts) >= 2 && strings.EqualFold(parts[1], "cancel") {
		if len(parts) < 3 {
			i.setStatusErr(i18n.T("give the id of the watcher: /watchers cancel <id>"))
			return
		}
		id := parts[2]
		if err := i.cfg.Carrier.SurfaceAction(ctx, sess, watchersSurface, "action", map[string]string{"id": "cancel:" + id}); err != nil {
			i.setStatusErr(i18n.T("the watcher was not cancelled: %s", err.Error()))
			return
		}
		i.setStatusOK(i18n.T("watcher %s is cancelled", id))
		return
	}
	sf, err := i.cfg.Carrier.Surface(ctx, sess, watchersSurface)
	if err != nil {
		i.setStatusErr(i18n.T("watchers unavailable: %s", err.Error()))
		return
	}
	i.OpenPanel("terva", extproto.PanelSpec{
		ID: watchersSurface, Title: i18n.T("Watchers"),
		Lines:  widgetLines(sf.Widgets, ""),
		Footer: i18n.T("/watchers cancel <id> stops a watcher"),
	})
}

// widgetLines flattens a widget tree into the lines of a text panel. An
// action becomes no line: the panel's footer names the command for it.
func widgetLines(ws []ctrlproto.Widget, indent string) []string {
	var out []string
	for _, w := range ws {
		switch w.Type {
		case "group":
			out = append(out, indent+w.Label)
			out = append(out, widgetLines(w.Children, indent+"  ")...)
		case "keyvalue":
			for _, kv := range w.Rows {
				out = append(out, indent+kv.Key+": "+kv.Value)
			}
		case "action":
		default:
			if w.Text != "" {
				out = append(out, indent+w.Text)
			}
		}
	}
	return out
}
