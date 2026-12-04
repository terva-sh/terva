package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
)

// repoSpec holds all parsed Go declarations needed by the generators.
type repoSpec struct {
	// methodsByConst maps Method constant name (e.g. MethodCardsList) -> wire verb ("cards.list").
	methodsByConst map[string]string
	// verbs holds all wire verbs from methods.go in sorted order.
	verbs []string
	// addrConsts holds exported string constants from ctrlproto/addr.go (e.g. AddrWorkspace).
	addrConsts map[string]string
	// stringEnums maps named string type (e.g. ReasoningSource, DefaultScope, DefaultSource, Kind)
	// to its non-empty string constant values in declaration order.
	stringEnums map[string][]string
	// workflowStatuses holds Status* string constants from packages/agent/workflow/runs/record.go.
	workflowStatuses []string
	// modelParamKinds holds wire param kind strings returned by paramKind in workspace_modelparams.go.
	modelParamKinds []string
	// eventTypes holds Event* string constants from ctrlproto/event.go.
	eventTypes []string
	// coreStructs holds wire structs parsed from packages/core/wire.go.
	coreStructs map[string]*structSpec
	// ctrlStructs holds wire structs parsed from packages/agent/ctrlproto/*.go.
	ctrlStructs map[string]*structSpec
	// controllers maps Controller interface name -> spec.
	controllers map[string]*controllerSpec
	// dispatch maps wire verb -> dispatch entry.
	dispatch map[string]*dispatchSpec
	// slashSpecs holds canonical slash commands parsed from packages/agent/slash/slash.go.
	slashSpecs []slashSpec
}

type structSpec struct {
	Name   string
	Source string // "core" or "ctrlproto"
	File   string
	Embeds []string // embedded type expressions (e.g. "CardSummary", "core.WireEvent")
	Fields []fieldSpec
}

type fieldSpec struct {
	GoName        string
	JSONName      string
	OmitEmpty     bool
	StringEncoded bool
	TypeExpr      ast.Expr
	TypeStr       string
}

type controllerSpec struct {
	Name    string
	File    string
	Methods []methodSig
}

type methodSig struct {
	Name    string
	Params  []paramSpec
	Results []ast.Expr // length 1 (error) or 2 (T, error)
}

type paramSpec struct {
	Name    string
	Type    ast.Expr
	TypeStr string
}

type dispatchSpec struct {
	MethodConst     string
	Verb            string
	ReceiverType    string
	ParamsType      string // "" if do/get
	ResultType      string // "" if do/act
	CalledMethod    string
	UsesSess        bool
	DirectParams    bool
	UnpackedFields  []string // e.g. ["Epoch", "Index"] when p.Epoch, p.Index are passed
	ResultWrapField string   // e.g. "Sessions" when returning ArchivedSessionsResult{Sessions: list}, err
}

type slashSpec struct {
	Name        string
	Aliases     []string
	Desc        string
	Group       string
	Hint        string
	Hidden      bool
	CancelsTurn bool
}

func parseRepo(root string) (*repoSpec, error) {
	spec := &repoSpec{
		methodsByConst: map[string]string{},
		addrConsts:     map[string]string{},
		stringEnums:    map[string][]string{},
		coreStructs:    map[string]*structSpec{},
		ctrlStructs:    map[string]*structSpec{},
		controllers:    map[string]*controllerSpec{},
		dispatch:       map[string]*dispatchSpec{},
	}

	if err := parseCoreWire(root, spec); err != nil {
		return nil, err
	}
	if err := parseCtrlProto(root, spec); err != nil {
		return nil, err
	}
	if err := parseDispatchTable(root, spec); err != nil {
		return nil, err
	}
	if err := parseWorkflowStatuses(root, spec); err != nil {
		return nil, err
	}
	if err := parseModelParamKinds(root, spec); err != nil {
		return nil, err
	}
	if err := parseSlashCatalog(root, spec); err != nil {
		return nil, err
	}

	return spec, nil
}

func parseCoreWire(root string, spec *repoSpec) error {
	path := filepath.Join(root, "packages", "core", "wire.go")
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		return fmt.Errorf("parse core/wire.go: %w", err)
	}
	for _, st := range extractWireStructs(f, "core", "wire.go") {
		spec.coreStructs[st.Name] = st
	}
	if len(spec.coreStructs) < 5 {
		return fmt.Errorf("expected >=5 wire structs in core/wire.go, found %d", len(spec.coreStructs))
	}
	return nil
}

func parseCtrlProto(root string, spec *repoSpec) error {
	dir := filepath.Join(root, "packages", "agent", "ctrlproto")
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		return fmt.Errorf("glob ctrlproto: %w", err)
	}
	sort.Strings(files)

	namedStringTypes := map[string]bool{}
	var parsedFiles []*ast.File
	var parsedNames []string

	for _, path := range files {
		base := filepath.Base(path)
		if strings.HasSuffix(base, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return fmt.Errorf("parse ctrlproto/%s: %w", base, err)
		}
		parsedFiles = append(parsedFiles, f)
		parsedNames = append(parsedNames, base)

		// Collect wire structs, controller interfaces, and named string types.
		for _, st := range extractWireStructs(f, "ctrlproto", base) {
			spec.ctrlStructs[st.Name] = st
		}
		for _, d := range f.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			for _, s := range gd.Specs {
				ts, ok := s.(*ast.TypeSpec)
				if !ok || !ts.Name.IsExported() {
					continue
				}
				switch t := ts.Type.(type) {
				case *ast.InterfaceType:
					if strings.HasSuffix(ts.Name.Name, "Controller") {
						cs, err := extractController(ts.Name.Name, base, t)
						if err != nil {
							return err
						}
						spec.controllers[cs.Name] = cs
					}
				case *ast.Ident:
					if t.Name == "string" {
						namedStringTypes[ts.Name.Name] = true
					}
				}
			}
		}
	}

	// Second pass: extract typed string constants (Method, Kind, ReasoningSource,
	// DefaultScope, DefaultSource, Group) and untyped addr/event constants.
	verbSet := map[string]bool{}
	for idx, f := range parsedFiles {
		base := parsedNames[idx]
		for _, d := range f.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			var lastType string
			for _, s := range gd.Specs {
				vs, ok := s.(*ast.ValueSpec)
				if !ok {
					continue
				}
				curType := ""
				if id, ok := vs.Type.(*ast.Ident); ok {
					curType = id.Name
					lastType = curType
				} else if vs.Type == nil && len(vs.Values) == 0 {
					curType = lastType
				} else if vs.Type == nil {
					lastType = ""
				}

				for i, n := range vs.Names {
					if i >= len(vs.Values) {
						continue
					}
					val, ok := stringLit(vs.Values[i])
					if !ok {
						continue
					}
					if curType == "Method" && strings.HasPrefix(n.Name, "Method") {
						spec.methodsByConst[n.Name] = val
						verbSet[val] = true
					}
					if curType != "" && namedStringTypes[curType] && val != "" {
						spec.stringEnums[curType] = append(spec.stringEnums[curType], val)
					}
					if base == "addr.go" && n.IsExported() {
						spec.addrConsts[n.Name] = val
					}
					if base == "event.go" && strings.HasPrefix(n.Name, "Event") {
						spec.eventTypes = append(spec.eventTypes, val)
					}
				}
			}
		}
	}

	for v := range verbSet {
		spec.verbs = append(spec.verbs, v)
	}
	sort.Strings(spec.verbs)

	if len(spec.verbs) < 90 {
		return fmt.Errorf("expected >=90 methods in ctrlproto/methods.go, found %d", len(spec.verbs))
	}
	if len(spec.ctrlStructs) < 250 {
		return fmt.Errorf("expected >=250 wire structs in ctrlproto, found %d", len(spec.ctrlStructs))
	}
	if len(spec.controllers) < 20 {
		return fmt.Errorf("expected >=20 controller interfaces in ctrlproto, found %d", len(spec.controllers))
	}
	return nil
}

func extractWireStructs(f *ast.File, source, file string) []*structSpec {
	var out []*structSpec
	for _, d := range f.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || gd.Tok != token.TYPE {
			continue
		}
		for _, s := range gd.Specs {
			ts, ok := s.(*ast.TypeSpec)
			if !ok || !ts.Name.IsExported() {
				continue
			}
			st, ok := ts.Type.(*ast.StructType)
			if !ok || st.Fields == nil {
				continue
			}
			ss := &structSpec{
				Name:   ts.Name.Name,
				Source: source,
				File:   file,
			}
			tagged := false
			for _, fld := range st.Fields.List {
				jsonName, omitEmpty, stringEncoded, skip, has := parseJSONTag(fld)
				if has {
					tagged = true
				}
				if skip {
					continue
				}
				typeStr := exprString(fld.Type)
				if len(fld.Names) == 0 {
					// Embedded struct: encoding/json inlines its fields.
					ss.Embeds = append(ss.Embeds, typeStr)
					continue
				}
				for _, n := range fld.Names {
					if !n.IsExported() {
						continue
					}
					jn := jsonName
					if jn == "" {
						jn = n.Name
					}
					ss.Fields = append(ss.Fields, fieldSpec{
						GoName:        n.Name,
						JSONName:      jn,
						OmitEmpty:     omitEmpty,
						StringEncoded: stringEncoded,
						TypeExpr:      fld.Type,
						TypeStr:       typeStr,
					})
				}
			}
			if tagged || len(ss.Embeds) > 0 {
				out = append(out, ss)
			}
		}
	}
	return out
}

func parseJSONTag(fld *ast.Field) (name string, omitEmpty, stringEncoded, skip, has bool) {
	if fld.Tag == nil {
		return "", false, false, false, false
	}
	raw := strings.Trim(fld.Tag.Value, "`")
	v, ok := reflect.StructTag(raw).Lookup("json")
	if !ok {
		return "", false, false, false, false
	}
	parts := strings.Split(v, ",")
	name = parts[0]
	if name == "-" && len(parts) == 1 {
		return "", false, false, true, true
	}
	for _, opt := range parts[1:] {
		switch opt {
		case "omitempty", "omitzero":
			omitEmpty = true
		case "string":
			stringEncoded = true
		}
	}
	return name, omitEmpty, stringEncoded, false, true
}

func extractController(name, file string, it *ast.InterfaceType) (*controllerSpec, error) {
	cs := &controllerSpec{Name: name, File: file}
	if it.Methods == nil {
		return cs, nil
	}
	for _, m := range it.Methods.List {
		if len(m.Names) != 1 {
			return nil, fmt.Errorf("controller %s has embedded interface or multi-name method", name)
		}
		ft, ok := m.Type.(*ast.FuncType)
		if !ok {
			return nil, fmt.Errorf("controller %s.%s is not a method", name, m.Names[0].Name)
		}
		sig := methodSig{Name: m.Names[0].Name}
		if ft.Params != nil {
			for _, p := range ft.Params.List {
				ts := exprString(p.Type)
				if len(p.Names) == 0 {
					sig.Params = append(sig.Params, paramSpec{Type: p.Type, TypeStr: ts})
				} else {
					for _, pn := range p.Names {
						sig.Params = append(sig.Params, paramSpec{Name: pn.Name, Type: p.Type, TypeStr: ts})
					}
				}
			}
		}
		if ft.Results != nil {
			for _, r := range ft.Results.List {
				reps := len(r.Names)
				if reps == 0 {
					reps = 1
				}
				for i := 0; i < reps; i++ {
					sig.Results = append(sig.Results, r.Type)
				}
			}
		}
		cs.Methods = append(cs.Methods, sig)
	}
	return cs, nil
}

func parseDispatchTable(root string, spec *repoSpec) error {
	path := filepath.Join(root, "packages", "agent", "ctrlproto", "dispatch_table.go")
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		return fmt.Errorf("parse dispatch_table.go: %w", err)
	}

	ast.Inspect(f, func(n ast.Node) bool {
		kv, ok := n.(*ast.KeyValueExpr)
		if !ok {
			return true
		}
		key, ok := kv.Key.(*ast.Ident)
		if !ok {
			return true
		}
		verb, ok := spec.methodsByConst[key.Name]
		if !ok {
			return true
		}
		call, ok := kv.Value.(*ast.CallExpr)
		if !ok {
			return true
		}
		var lit *ast.FuncLit
		for _, a := range call.Args {
			if fl, ok := a.(*ast.FuncLit); ok {
				lit = fl
				break
			}
		}
		if lit == nil || lit.Type.Params == nil {
			return true
		}

		// Flatten func literal params: (recv RecvT, ctx context.Context, f Frame[, p ParamsT])
		var pNames []string
		var pTypes []ast.Expr
		for _, p := range lit.Type.Params.List {
			if len(p.Names) == 0 {
				pNames = append(pNames, "")
				pTypes = append(pTypes, p.Type)
				continue
			}
			for _, pn := range p.Names {
				pNames = append(pNames, pn.Name)
				pTypes = append(pTypes, p.Type)
			}
		}
		if len(pTypes) < 3 {
			return true
		}

		de := &dispatchSpec{
			MethodConst:  key.Name,
			Verb:         verb,
			ReceiverType: exprString(pTypes[0]),
		}
		recvName := pNames[0]
		frameName := pNames[2]
		paramsName := ""
		if len(pTypes) >= 4 {
			de.ParamsType = exprString(pTypes[3])
			paramsName = pNames[3]
		}
		if lit.Type.Results != nil && len(lit.Type.Results.List) == 2 {
			de.ResultType = exprString(lit.Type.Results.List[0].Type)
		}

		// Inspect the call to recv.<Method>(...) and any wrapper return struct.
		var callExpr *ast.CallExpr
		ast.Inspect(lit.Body, func(node ast.Node) bool {
			ce, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := ce.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if x, ok := sel.X.(*ast.Ident); ok && x.Name == recvName {
				if de.CalledMethod == "" {
					de.CalledMethod = sel.Sel.Name
					callExpr = ce
				}
			}
			return true
		})

		if callExpr != nil {
			for _, arg := range callExpr.Args {
				switch a := arg.(type) {
				case *ast.SelectorExpr:
					if id, ok := a.X.(*ast.Ident); ok {
						if id.Name == frameName && a.Sel.Name == "Sess" {
							de.UsesSess = true
						} else if paramsName != "" && id.Name == paramsName {
							de.UnpackedFields = append(de.UnpackedFields, a.Sel.Name)
						}
					}
				case *ast.Ident:
					if paramsName != "" && a.Name == paramsName {
						de.DirectParams = true
					}
				}
			}
		}

		// Detect return WrapperStruct{Field: val}, err
		for _, stmt := range lit.Body.List {
			ret, ok := stmt.(*ast.ReturnStmt)
			if !ok || len(ret.Results) != 2 {
				continue
			}
			cl, ok := ret.Results[0].(*ast.CompositeLit)
			if !ok || len(cl.Elts) != 1 {
				continue
			}
			if kv, ok := cl.Elts[0].(*ast.KeyValueExpr); ok {
				if k, ok := kv.Key.(*ast.Ident); ok {
					de.ResultWrapField = k.Name
				}
			}
		}

		spec.dispatch[verb] = de
		return true
	})

	if len(spec.dispatch) < 140 {
		return fmt.Errorf("expected >=140 dispatch entries, found %d", len(spec.dispatch))
	}
	return nil
}

func parseWorkflowStatuses(root string, spec *repoSpec) error {
	path := filepath.Join(root, "packages", "agent", "workflow", "runs", "record.go")
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		return fmt.Errorf("parse workflow/runs/record.go: %w", err)
	}
	for _, d := range f.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || gd.Tok != token.CONST {
			continue
		}
		for _, s := range gd.Specs {
			vs, ok := s.(*ast.ValueSpec)
			if !ok {
				continue
			}
			id, ok := vs.Type.(*ast.Ident)
			if !ok || id.Name != "Status" {
				continue
			}
			for i, n := range vs.Names {
				if !strings.HasPrefix(n.Name, "Status") || i >= len(vs.Values) {
					continue
				}
				if val, ok := stringLit(vs.Values[i]); ok && val != "" {
					spec.workflowStatuses = append(spec.workflowStatuses, val)
				}
			}
		}
	}
	if len(spec.workflowStatuses) < 4 {
		return fmt.Errorf("expected >=4 workflow statuses in record.go, found %d", len(spec.workflowStatuses))
	}
	return nil
}

func parseModelParamKinds(root string, spec *repoSpec) error {
	path := filepath.Join(root, "packages", "agent", "workspace", "workspace_modelparams.go")
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		return fmt.Errorf("parse workspace_modelparams.go: %w", err)
	}
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "paramKind" || fn.Body == nil {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			ret, ok := n.(*ast.ReturnStmt)
			if !ok || len(ret.Results) != 1 {
				return true
			}
			if val, ok := stringLit(ret.Results[0]); ok && val != "" {
				spec.modelParamKinds = append(spec.modelParamKinds, val)
			}
			return true
		})
	}
	if len(spec.modelParamKinds) < 4 {
		return fmt.Errorf("expected >=4 model param kinds in workspace_modelparams.go, found %d", len(spec.modelParamKinds))
	}
	return nil
}

func parseSlashCatalog(root string, spec *repoSpec) error {
	path := filepath.Join(root, "packages", "agent", "slash", "slash.go")
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		return fmt.Errorf("parse slash/slash.go: %w", err)
	}

	// Resolve package-level string vars (groupSession, groupContext, ...)
	vars := map[string]string{}
	for _, d := range f.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || gd.Tok != token.VAR {
			continue
		}
		for _, s := range gd.Specs {
			vs, ok := s.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, n := range vs.Names {
				if i >= len(vs.Values) {
					continue
				}
				if val, ok := evalStringOrI18nM(vs.Values[i], vars); ok {
					vars[n.Name] = val
				}
			}
		}
	}

	// Parse `var registry = []Spec{ ... }`
	for _, d := range f.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || gd.Tok != token.VAR {
			continue
		}
		for _, s := range gd.Specs {
			vs, ok := s.(*ast.ValueSpec)
			if !ok || len(vs.Names) != 1 || vs.Names[0].Name != "registry" || len(vs.Values) != 1 {
				continue
			}
			cl, ok := vs.Values[0].(*ast.CompositeLit)
			if !ok {
				continue
			}
			for _, elt := range cl.Elts {
				item, ok := elt.(*ast.CompositeLit)
				if !ok {
					continue
				}
				var sc slashSpec
				for _, field := range item.Elts {
					kv, ok := field.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					k, ok := kv.Key.(*ast.Ident)
					if !ok {
						continue
					}
					switch k.Name {
					case "Name":
						sc.Name, _ = evalStringOrI18nM(kv.Value, vars)
					case "Desc":
						sc.Desc, _ = evalStringOrI18nM(kv.Value, vars)
					case "Group":
						sc.Group, _ = evalStringOrI18nM(kv.Value, vars)
					case "Hint":
						sc.Hint, _ = evalStringOrI18nM(kv.Value, vars)
					case "Hidden":
						if id, ok := kv.Value.(*ast.Ident); ok {
							sc.Hidden = id.Name == "true"
						}
					case "CancelsTurn":
						if id, ok := kv.Value.(*ast.Ident); ok {
							sc.CancelsTurn = id.Name == "true"
						}
					case "Aliases":
						if al, ok := kv.Value.(*ast.CompositeLit); ok {
							for _, ae := range al.Elts {
								if av, ok := stringLit(ae); ok {
									sc.Aliases = append(sc.Aliases, av)
								}
							}
						}
					}
				}
				if sc.Name != "" {
					spec.slashSpecs = append(spec.slashSpecs, sc)
				}
			}
		}
	}

	if len(spec.slashSpecs) < 20 {
		return fmt.Errorf("expected >=20 slash commands in slash.go, found %d", len(spec.slashSpecs))
	}
	return nil
}

func evalStringOrI18nM(e ast.Expr, vars map[string]string) (string, bool) {
	if s, ok := stringLit(e); ok {
		return s, true
	}
	if id, ok := e.(*ast.Ident); ok {
		v, exists := vars[id.Name]
		return v, exists
	}
	if ce, ok := e.(*ast.CallExpr); ok && len(ce.Args) == 1 {
		if sel, ok := ce.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "M" {
			return stringLit(ce.Args[0])
		}
	}
	return "", false
}

func stringLit(e ast.Expr) (string, bool) {
	bl, ok := e.(*ast.BasicLit)
	if !ok || bl.Kind != token.STRING {
		return "", false
	}
	v, err := strconv.Unquote(bl.Value)
	if err != nil {
		return "", false
	}
	return v, true
}

func exprString(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.StarExpr:
		return "*" + exprString(t.X)
	case *ast.ArrayType:
		if t.Len == nil {
			return "[]" + exprString(t.Elt)
		}
		return "[" + exprString(t.Len) + "]" + exprString(t.Elt)
	case *ast.MapType:
		return "map[" + exprString(t.Key) + "]" + exprString(t.Value)
	case *ast.SelectorExpr:
		return exprString(t.X) + "." + t.Sel.Name
	case *ast.InterfaceType:
		if t.Methods == nil || len(t.Methods.List) == 0 {
			return "any"
		}
		return "interface{...}"
	case *ast.BasicLit:
		return t.Value
	default:
		return fmt.Sprintf("?%T", e)
	}
}
