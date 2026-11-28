package mcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"

	"terva.sh/terva/packages/agent/tools/resultcap"
	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/i18n"
	"terva.sh/terva/packages/provider"
)

func decodeBase64(s string) ([]byte, error) {
	return base64.StdEncoding.DecodeString(s)
}

// ToolInfo is one MCP tool ready for the agent's registry, already
// namespaced.
type ToolInfo struct {
	client      *Client
	wireName    string
	Server      string
	Name        string // namespaced: mcp_<server>_<tool>
	Description string
	Schema      json.RawMessage
	// ReadOnly mirrors the server's readOnlyHint annotation, unless the tool
	// also claims destructiveHint.
	ReadOnly bool
	// Transport is the server's configured wire: "stdio" or "http".
	Transport string
	// RemoteRelay reports that the server marked itself as a relay to a
	// remote server, as terva-mcp-bridge does (see markedRemote).
	RemoteRelay bool
}

// Remote reports whether a call to the tool leaves this machine. Every
// transport except stdio counts as remote, so an empty value or a transport
// added later fails closed. A stdio server counts as remote when it marked
// itself as a relay, because terva spawns it here but it sends each call on.
func (t ToolInfo) Remote() bool { return t.Transport != "stdio" || t.RemoteRelay }

// NamespaceTool builds the registry name for a server's tool. The
// mcp_ prefix keeps origins visible in transcripts, permission rules
// ("mcp_*" globs) and collision messages — the ownership-metadata
// lesson from Goose (docs/plans/harness-landscape-2026.md A1).
func NamespaceTool(server, tool string) string {
	clean := func(s string) string {
		return strings.Map(func(r rune) rune {
			switch {
			case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
				return r
			}
			return '_'
		}, s)
	}
	return "mcp_" + clean(server) + "_" + clean(tool)
}

// Manager owns the configured MCP server subprocesses for one run.
type Manager struct {
	mu      sync.Mutex
	clients map[string]*Client
	// routes maps the namespaced registry name back to its server and
	// original tool name.
	routes map[string]route
	warns  []string
	// cwd is the project directory every server subprocess runs in,
	// captured at StartAll so a mid-session StartOne inherits it too.
	cwd string
	// onToolsChanged, if set, is invoked (off-lock) after a server dies
	// unexpectedly and its routes are withdrawn, so the host can rebuild the
	// live tool registry. Mirrors the extension manager's SetOnReload.
	onToolsChanged func()

	// closed is set by StopAll. A StartOne that finishes after StopAll stops
	// its own server, because StopAll could not see that server to stop it.
	closed bool
	// life ends at StopAll and aborts a StartOne still in its handshake. It
	// is the manager's own: StartAll's context can be a request's, and a
	// later StartOne must not fail because that request ended.
	life       context.Context
	endLife    context.CancelFunc
	inProgress sync.WaitGroup // counts the StartOne calls StopAll waits for
}

type route struct {
	server string
	tool   string
}

// StartAll spawns every configured server and lists its tools.
// Failures are per-server warnings, never fatal: one broken MCP
// server must not take the session down. cwd is the project directory
// the servers run in (empty inherits terva's process cwd). stderrFor
// supplies a log sink per server (nil means discard).
func StartAll(ctx context.Context, cfg *Config, cwd string, stderrFor func(server string) io.Writer) *Manager {
	m := &Manager{clients: map[string]*Client{}, routes: map[string]route{}, cwd: cwd}
	m.life, m.endLife = context.WithCancel(context.Background())
	if cfg == nil || len(cfg.Servers) == 0 {
		return m
	}
	names := make([]string, 0, len(cfg.Servers))
	for name := range cfg.Servers {
		names = append(names, name)
	}
	sort.Strings(names) // deterministic startup + collision order

	var wg sync.WaitGroup
	for _, name := range names {
		wg.Add(1)
		go func(name string, sc ServerConfig) {
			defer wg.Done()
			var stderr io.Writer
			if stderrFor != nil {
				stderr = stderrFor(name)
			}
			cl, err := Start(ctx, name, sc, m.cwd, stderr)
			m.mu.Lock()
			defer m.mu.Unlock()
			if err != nil {
				m.warns = append(m.warns, fmt.Sprintf("mcp server %s: %v", name, err))
				return
			}
			m.clients[name] = cl
			go m.watch(name, cl)
		}(name, cfg.Servers[name])
	}
	wg.Wait()

	// Index tools after all servers are up, in sorted-server order so
	// collisions resolve deterministically (first registration wins,
	// same convention as extensions).
	m.mu.Lock()
	for _, name := range names {
		if cl := m.clients[name]; cl != nil {
			m.indexRoutesLocked(name, cl)
		}
	}
	m.mu.Unlock()
	return m
}

// A server writes its tools' descriptions and schemas, and terva places them
// verbatim in the cached prompt prefix. There they cost every later request,
// and they reach the model with the weight of a tool definition. These limits
// are the caps Aura measured on real servers, after it flagged the uncapped
// text as an injection and flood surface (its commit 66e014a5b).
//
// A tool over either limit is withdrawn, never cut. A cut description can drop
// the sentence that matters, and a cut schema no longer says what the server
// accepts. Aura's fallback, an empty {} schema, leaves the tool uncallable
// without a word to anyone.
const (
	// maxToolDescriptionBytes bounds one tool's description.
	maxToolDescriptionBytes = 4 << 10
	// maxToolSchemaBytes bounds one tool's input schema, measured compact,
	// which is how a provider sends it. A server's indentation does not count.
	maxToolSchemaBytes = 16 << 10
)

// oversizedMetadata explains why a tool's server-supplied text is over its
// limit, or returns "" when it fits.
func oversizedMetadata(t ToolDef) string {
	if n := len(t.Description); n > maxToolDescriptionBytes {
		return i18n.T("tool %s withdrawn: its description is %d bytes, over the %d-byte limit", t.Name, n, maxToolDescriptionBytes)
	}
	if n := compactLen(t.InputSchema); n > maxToolSchemaBytes {
		return i18n.T("tool %s withdrawn: its input schema is %d bytes, over the %d-byte limit", t.Name, n, maxToolSchemaBytes)
	}
	return ""
}

// compactLen is the size of raw JSON with insignificant whitespace removed,
// or its raw size when it does not parse.
func compactLen(raw json.RawMessage) int {
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		return len(raw)
	}
	return b.Len()
}

// indexRoutesLocked registers (or re-registers) the namespaced routes
// for one already-started client. The caller holds m.mu. First
// registration wins on collision with a *different* server — the same
// convention StartAll's sorted pass uses — and a tool whose namespace is
// already taken is recorded as shadowed. Re-indexing the same server is
// harmless (its own routes overwrite themselves).
//
// A tool whose metadata is over its limit gets no route, which withdraws it
// from Tools, Call and Status at once, and a warning that the /mcp dialog
// shows.
func (m *Manager) indexRoutesLocked(name string, cl *Client) {
	for _, t := range cl.Tools() {
		ns := NamespaceTool(name, t.Name)
		if why := oversizedMetadata(t); why != "" {
			m.warns = append(m.warns, fmt.Sprintf("mcp server %s: %s", name, why))
			continue
		}
		if r, taken := m.routes[ns]; taken && r.server != name {
			m.warns = append(m.warns, fmt.Sprintf("mcp server %s: tool %s shadowed (name %s already registered)", name, t.Name, ns))
			continue
		}
		m.routes[ns] = route{server: name, tool: t.Name}
	}
}

// clearServerWarnsLocked drops any accumulated warnings for one server so
// a repeated StartOne/StopOne cycle doesn't pile up stale messages. The
// caller holds m.mu.
func (m *Manager) clearServerWarnsLocked(name string) {
	prefix := "mcp server " + name + ":"
	kept := m.warns[:0]
	for _, w := range m.warns {
		if !strings.HasPrefix(w, prefix) {
			kept = append(kept, w)
		}
	}
	m.warns = kept
}

// StartOne spawns a single configured server mid-session and indexes its
// tools. Idempotent: a server already running is left untouched. On
// failure the error is recorded as a warning *and* returned, so the
// caller (the /mcp dialog) can surface "failed to start" while the
// session carries on. stderr supplies the per-server log sink (nil means
// discard). Intended for single-threaded callers (the TUI loop).
//
// A StartOne that StopAll overtakes returns an error and leaves no server.
// StopAll ends the start in progress, and a start that finished anyway stops
// its server here.
func (m *Manager) StartOne(ctx context.Context, name string, sc ServerConfig, stderr io.Writer) error {
	if m == nil {
		return fmt.Errorf("mcp manager is nil")
	}
	m.mu.Lock()
	_, running := m.clients[name]
	closed := m.closed
	if !running && !closed {
		// 🔑 Add under the lock, before StopAll can set closed and Wait.
		m.inProgress.Add(1)
	}
	m.mu.Unlock()
	if closed {
		return errManagerStopped
	}
	if running {
		return nil
	}
	defer m.inProgress.Done()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(m.life, cancel)()
	cl, err := Start(ctx, name, sc, m.cwd, stderr)
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		// 🚨 Start can win its race with the cancel, so this check is what
		// keeps a server from outliving the manager.
		if cl != nil {
			cl.Stop()
		}
		return errManagerStopped
	}
	defer m.mu.Unlock()
	m.clearServerWarnsLocked(name)
	if err != nil {
		m.warns = append(m.warns, fmt.Sprintf("mcp server %s: %v", name, err))
		return err
	}
	m.clients[name] = cl
	m.indexRoutesLocked(name, cl)
	go m.watch(name, cl)
	return nil
}

// errManagerStopped is the StartOne error after StopAll.
var errManagerStopped = errors.New("mcp manager is stopped")

// SetOnToolsChanged registers a callback invoked (off-lock) after the set of
// available tools changes because a server died unexpectedly and its tools
// were withdrawn. The host wires this to its live tool-registry rebuild
// (the same seam extension reloads use). Nil disables it.
func (m *Manager) SetOnToolsChanged(fn func()) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.onToolsChanged = fn
	m.mu.Unlock()
}

// watch waits for one client's read loop to exit. If the client is still the
// one registered under its name, the exit was an unexpected death (StopOne and
// StopAll delete from the map before stopping, so an intentional shutdown is
// already gone here): withdraw its routes, drop it so Status/Tools stop
// reporting it, record a warning, and ask the host to refresh its tools.
// Automatic restart is intentionally left to a later feature — truthful status
// and discovery are the requirement.
func (m *Manager) watch(name string, cl *Client) {
	<-cl.Done()
	m.mu.Lock()
	if m.clients[name] != cl {
		// Already removed by an intentional Stop — not a crash.
		m.mu.Unlock()
		return
	}
	delete(m.clients, name)
	for ns, r := range m.routes {
		if r.server == name {
			delete(m.routes, ns)
		}
	}
	m.warns = append(m.warns, fmt.Sprintf("mcp server %s: connection closed unexpectedly; its tools were withdrawn", name))
	onChanged := m.onToolsChanged
	m.mu.Unlock()
	cl.Stop() // reap the dead subprocess (closed is already set, so this is fast)
	if onChanged != nil {
		onChanged()
	}
}

// StopOne stops a single running server and removes its routes. No-op if
// the server isn't running. Client.Stop (which can block through the stdio
// grace and terminate grace) runs off-lock, matching StopAll.
func (m *Manager) StopOne(name string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	cl := m.clients[name]
	delete(m.clients, name)
	for ns, r := range m.routes {
		if r.server == name {
			delete(m.routes, ns)
		}
	}
	m.clearServerWarnsLocked(name)
	m.mu.Unlock()
	if cl != nil {
		cl.Stop()
	}
}

// ServerStatus is one server's live state for the /mcp dialog.
type ServerStatus struct {
	Name      string
	Connected bool   // a live client is held (spawned + handshook + listed)
	ToolCount int    // routed (non-shadowed) tools currently exposed
	Info      string // serverInfo name reported at initialize, if any
}

// Status reports the live state of every server the manager currently
// holds a client for. Configured-but-disabled or failed-to-start servers
// have no client and are absent here, so the dialog overlays this on the
// authoritative config-driven row set rather than treating it as the row
// set itself.
func (m *Manager) Status() []ServerStatus {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]ServerStatus, 0, len(m.clients))
	for _, name := range sortedKeys(m.clients) {
		count := 0
		for _, r := range m.routes {
			if r.server == name {
				count++
			}
		}
		out = append(out, ServerStatus{Name: name, Connected: true, ToolCount: count, Info: m.clients[name].serverInfo})
	}
	return out
}

// Warnings returns startup problems for the host to surface.
func (m *Manager) Warnings() []string {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.warns...)
}

// Tools lists every available namespaced tool.
func (m *Manager) Tools() []ToolInfo {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []ToolInfo
	for _, name := range sortedKeys(m.clients) {
		cl := m.clients[name]
		for _, t := range cl.Tools() {
			ns := NamespaceTool(name, t.Name)
			// The tool check matters when two of one server's names clean to
			// the same namespace and only one of them holds the route, as when
			// the other was withdrawn for its metadata.
			if r, ok := m.routes[ns]; !ok || r.server != name || r.tool != t.Name {
				continue // shadowed or withdrawn
			}
			out = append(out, ToolInfo{client: cl, wireName: t.Name, Server: name, Name: ns, Description: t.Description, Schema: t.InputSchema, ReadOnly: t.readOnly(), Transport: cl.kind, RemoteRelay: cl.remoteRelay})
		}
	}
	return out
}

// Call routes a namespaced tool call to its server.
func (m *Manager) Call(ctx context.Context, namespaced string, args json.RawMessage) (CallResult, error) {
	m.mu.Lock()
	r, ok := m.routes[namespaced]
	cl := m.clients[r.server]
	m.mu.Unlock()
	if !ok || cl == nil {
		return CallResult{}, fmt.Errorf("unknown mcp tool %s", namespaced)
	}
	return cl.CallTool(ctx, r.tool, args)
}

// stopAllDeadline bounds StopAll. It outlasts the stdio escalation, so every
// stdio Close has issued its group kill by the deadline, and the margin gives
// the killed group time to be reaped.
const stopAllDeadline = stdioCloseGrace + stdioTerminateGrace + 2*time.Second

// StopAll shuts every server down at once and returns within stopAllDeadline.
// A server that is still stopping then is abandoned to finish in the
// background. The watcher does not report the stop as a crash, because the
// clients leave the map before any of them stops. StopAll also ends each
// StartOne in progress and waits for it under the same deadline. A StartOne
// after StopAll fails.
func (m *Manager) StopAll() {
	if m == nil {
		return
	}
	deadline := time.Now().Add(stopAllDeadline)
	m.mu.Lock()
	m.closed = true
	clients := make([]*Client, 0, len(m.clients))
	for _, c := range m.clients {
		clients = append(clients, c)
	}
	m.clients = map[string]*Client{}
	m.mu.Unlock()
	if m.endLife != nil {
		m.endLife()
	}
	stopConcurrently(clients, stopAllDeadline)
	starts := make(chan struct{})
	go func() {
		m.inProgress.Wait()
		close(starts)
	}()
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case <-starts:
	case <-timer.C:
	}
}

// stopConcurrently stops every client at once. It reports whether all of them
// stopped before the deadline. A sequential loop added one stdio grace per
// server that held out, which several hung servers turned into a long exit.
func stopConcurrently(clients []*Client, deadline time.Duration) bool {
	var wg sync.WaitGroup
	for _, c := range clients {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.Stop()
		}()
	}
	stopped := make(chan struct{})
	go func() {
		wg.Wait()
		close(stopped)
	}()
	timer := time.NewTimer(deadline)
	defer timer.Stop()
	select {
	case <-stopped:
		return true
	case <-timer.C:
		return false
	}
}

// Tool adapts one MCP tool to core.Tool for the agent registry.
type Tool struct {
	info ToolInfo
}

// NewTool binds the adapter to the client that supplied its metadata. A
// stopped client fails calls instead of forwarding them to its replacement.
func (m *Manager) NewTool(info ToolInfo) *Tool {
	if info.client == nil {
		// Preserve callers that construct ToolInfo themselves. Resolve once,
		// including metadata, rather than looking up the name at execution.
		for _, current := range m.Tools() {
			if current.Name == info.Name {
				info = current
				break
			}
		}
	}
	return &Tool{info: info}
}

func (t *Tool) Name() string        { return t.info.Name }
func (t *Tool) Description() string { return t.info.Description }

// Extension reports this tool's capability group for lazy tool visibility
// (retro H2·b): "mcp:<server>", mirroring the label the build merge assigns
// (build/wiring.go). It matches the accessor an extension tool exposes, so a
// group classifier can treat MCP and extension tools uniformly by interface.
func (t *Tool) Extension() string { return "mcp:" + t.info.Server }
func (t *Tool) Schema() json.RawMessage {
	if len(t.info.Schema) == 0 {
		return json.RawMessage(`{"type":"object"}`)
	}
	return t.info.Schema
}

func (t *Tool) Execute(ctx context.Context, args json.RawMessage, progress func(string)) (core.ToolResult, error) {
	if t.info.client == nil {
		return core.ToolResult{}, fmt.Errorf("unknown mcp tool %s", t.info.Name)
	}
	res, err := t.info.client.CallTool(ctx, t.info.wireName, args)
	if err != nil {
		return core.ToolResult{}, err
	}
	omitted := len(res.StructuredContent) > 1<<20
	if omitted {
		res.StructuredContent = nil
	}
	var content []provider.Content
	for _, c := range res.Content {
		switch c.Type {
		case "text":
			content = append(content, provider.TextBlock{Text: c.Text})
		case "image":
			if raw, derr := decodeBase64(c.Data); derr == nil {
				content = append(content, provider.ImageBlock{MimeType: c.MimeType, Data: raw})
			} else {
				content = append(content, provider.TextBlock{Text: "[image from MCP server dropped: undecodable base64]"})
			}
		default:
			// Resources and future content kinds degrade to their JSON
			// so nothing is silently lost.
			b, _ := json.Marshal(c)
			content = append(content, provider.TextBlock{Text: string(b)})
		}
	}
	if len(content) == 0 {
		content = append(content, provider.TextBlock{Text: ""})
	}
	// The server decides how much text it returns, up to the 4 MiB frame
	// limit, so bound it here the way bash and read bound their own output.
	content, spill := resultcap.Cap(content, "mcp")
	resultcap.Track(ctx, spill)
	out := core.ToolResult{Content: content, StructuredContent: res.StructuredContent, StructuredContentOmitted: omitted, IsError: res.IsError}
	if spill != "" {
		out.Details = map[string]any{"full_output_path": spill}
	}
	return out, nil
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
