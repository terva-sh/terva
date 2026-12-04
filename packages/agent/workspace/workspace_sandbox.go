package workspace

import (
	"context"

	"terva.sh/terva/packages/agent/config"
	"terva.sh/terva/packages/agent/ctrlproto"
	"terva.sh/terva/packages/i18n"
)

var _ ctrlproto.SandboxController = (*Workspace)(nil)

// Jail locks the workspace filesystem sandbox to its configured roots. When
// p.Always is true, any persisted unjail exception for this workspace's CWD is
// removed so confinement survives restarts.
func (w *Workspace) Jail(_ context.Context, p ctrlproto.SandboxJailParams) (ctrlproto.SandboxJailResult, error) {
	if w.sandbox == nil {
		return ctrlproto.SandboxJailResult{}, ctrlproto.Errorf(ctrlproto.CodeUnsupported, "%s", i18n.T("sandbox not available in this build"))
	}
	w.sandbox.Lock()
	defer w.BroadcastAll(ctrlproto.SurfaceUpdatedEvent("permissions"))
	if p.Always {
		if err := config.RejailPath(w.cwd); err != nil {
			return ctrlproto.SandboxJailResult{}, ctrlproto.Errorf(ctrlproto.CodeInternal, "/jail: %v", err)
		}
	}
	return ctrlproto.SandboxJailResult{
		Jailed: w.sandbox.Locked(),
		CWD:    w.cwd,
		Roots:  w.sandbox.Roots(),
	}, nil
}

// Unjail unlocks the workspace filesystem sandbox. When p.Always is true, the
// unjail exception is persisted for this workspace's CWD.
func (w *Workspace) Unjail(_ context.Context, p ctrlproto.SandboxUnjailParams) (ctrlproto.SandboxUnjailResult, error) {
	if w.sandbox == nil {
		return ctrlproto.SandboxUnjailResult{}, ctrlproto.Errorf(ctrlproto.CodeUnsupported, "%s", i18n.T("sandbox not available in this build"))
	}
	w.sandbox.Unlock()
	defer w.BroadcastAll(ctrlproto.SurfaceUpdatedEvent("permissions"))
	if p.Always {
		if err := config.UnjailPath(w.cwd, false); err != nil {
			return ctrlproto.SandboxUnjailResult{}, ctrlproto.Errorf(ctrlproto.CodeInternal, "/unjail: %v", err)
		}
	}
	return ctrlproto.SandboxUnjailResult{
		Jailed: w.sandbox.Locked(),
		CWD:    w.cwd,
	}, nil
}
