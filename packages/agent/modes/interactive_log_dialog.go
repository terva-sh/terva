package modes

import (
	"context"
	"time"

	"terva.sh/terva/packages/agent/ctrlproto"
	"terva.sh/terva/packages/i18n"
)

// openLogDialog reads an extension's ("ext") or MCP server's ("mcp") log
// tail via the daemon's LogTailController and shows it in the scrollable
// viewer. Opened with 'l' from /extensions and /mcp.
func (i *Interactive) openLogDialog(kind, name string) {
	lc, ok := i.cfg.Carrier.(ctrlproto.LogTailController)
	if i.logDialog == nil || !ok {
		i.setStatusErr(i18n.T("log viewing is not available in this build"))
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	res, err := lc.ReadLogTail(ctx, ctrlproto.LogsTailParams{Kind: kind, Name: name})
	if err != nil {
		i.setStatusErr(err.Error())
		return
	}
	if len(res.Lines) == 0 {
		i.setStatusOK("no log for " + name + " yet")
		return
	}
	label := "log · " + name
	if kind == "mcp" {
		label = "mcp log · " + name
	}
	i.logDialog.Open(label, res.Lines)
	i.invalidate()
}
