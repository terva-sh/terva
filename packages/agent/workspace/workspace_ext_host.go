package workspace

import (
	"context"
	"time"

	"terva.sh/terva/packages/agent/ctrlproto"
	"terva.sh/terva/packages/i18n"
)

var _ ctrlproto.ExtensionsHostController = (*Workspace)(nil)

// InvokeExtensionCommand runs an extension slash command on sess and returns
// its structured response. When the response opens a panel, the daemon also
// mounts the panel on its "ext:<owner>:<id>" surface so key/close events route
// identically for local and remote clients.
func (w *Workspace) InvokeExtensionCommand(ctx context.Context, sess string, p ctrlproto.ExtInvokeParams) (ctrlproto.ExtInvokeResult, error) {
	s, err := w.resolve(sess)
	if err != nil {
		return ctrlproto.ExtInvokeResult{}, err
	}
	if p.Name == "" {
		return ctrlproto.ExtInvokeResult{}, ctrlproto.Errorf(ctrlproto.CodeBadRequest, "%s", i18n.T("extensions.invoke: missing name"))
	}
	if s.extMgr == nil || !s.extMgr.HasCommand(p.Name) {
		return ctrlproto.ExtInvokeResult{}, ctrlproto.Errorf(ctrlproto.CodeNotFound, "%s", i18n.T("no command /%s", p.Name))
	}
	runCtx, cancel := context.WithTimeout(ctx, webExtCommandTimeout)
	defer cancel()
	resp, err := s.extMgr.Invoke(runCtx, p.Name, p.Args, webExtCommandTimeout)
	if err != nil {
		return ctrlproto.ExtInvokeResult{}, ctrlproto.Errorf(ctrlproto.CodeInternal, "command /%s: %v", p.Name, err)
	}
	owner := s.extMgr.CommandOwner(p.Name)
	if owner == "" {
		owner = p.Name
	}
	out := ctrlproto.ExtInvokeResult{
		Action:  resp.Action,
		Owner:   owner,
		Display: resp.Display,
		Insert:  resp.Insert,
		Prompt:  resp.Prompt,
		Error:   resp.Error,
	}
	if resp.Action == "open_panel" && resp.OpenPanel != nil {
		s.paneOpen(owner, *resp.OpenPanel)
		out.OpenPanel = &ctrlproto.ExtPanelSpec{
			ID:     resp.OpenPanel.ID,
			Title:  resp.OpenPanel.Title,
			Lines:  resp.OpenPanel.Lines,
			Footer: resp.OpenPanel.Footer,
		}
	}
	return out, nil
}

// ReloadExtensions stops and respawns sess's extensions and broadcasts surface
// updates so all attached clients refresh their commands and status segments.
func (w *Workspace) ReloadExtensions(ctx context.Context, sess string) (ctrlproto.ExtReloadResult, error) {
	s, err := w.resolve(sess)
	if err != nil {
		return ctrlproto.ExtReloadResult{}, err
	}
	if s.extMgr == nil {
		return ctrlproto.ExtReloadResult{}, ctrlproto.Errorf(ctrlproto.CodeUnsupported, "%s", i18n.T("no extension manager in this build"))
	}
	stats := s.extMgr.Reload(ctx, 2*time.Second)
	s.broadcast(ctrlproto.SurfacesChangedEvent())
	s.broadcast(ctrlproto.SurfaceUpdatedEvent("commands"))
	s.broadcast(ctrlproto.SurfaceUpdatedEvent("status"))
	out := ctrlproto.ExtReloadResult{
		Stopped: stats.Stopped,
		Loaded:  stats.Loaded,
		Ready:   stats.Ready,
	}
	for _, e := range stats.Errors {
		if e != nil {
			out.Errors = append(out.Errors, e.Error())
		}
	}
	return out, nil
}
