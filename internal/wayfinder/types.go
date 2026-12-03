package wayfinder

import (
	"cmp"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.laravel.com/internal/wayfinder/source"
)

// EnvVariable is a variable of the application's .env file.
type EnvVariable struct {
	Key   string
	Value string
}

// namespaced collects types.d.ts as PHP Wayfinder's TypeScript class does:
// one block per dotted path, nested in namespaces by its segments.
type namespaced struct {
	root block
}

// block is a namespace, a type, or both, as Collection::undot leaves them.
type block struct {
	text     string
	meta     []string
	keys     []string
	children map[string]*block
}

// add returns the block at path, creating it with text. A path that has a
// block already keeps it, so another route only adds to its @see lines.
func (n *namespaced) add(path, text string) *block {
	node := &n.root
	for segment := range strings.SplitSeq(path, ".") {
		if node.children == nil {
			node.children = map[string]*block{}
		}
		child, ok := node.children[segment]
		if !ok {
			child = &block{}
			node.children[segment] = child
			node.keys = append(node.keys, segment)
		}
		node = child
	}
	if node.text == "" {
		node.text = text
	}

	return node
}

func (b *block) see(meta ...string) {
	for _, line := range meta {
		if !slices.Contains(b.meta, line) {
			b.meta = append(b.meta, line)
		}
	}
}

// String writes the namespaces as getNamespacedFormatted does, with a blank
// line before each namespace and type that doesn't open a namespace.
func (n *namespaced) String() string {
	var lines []string
	format(&n.root, 0, &lines)
	var b strings.Builder
	for i, line := range lines {
		if i > 0 {
			b.WriteByte('\n')
			if !strings.Contains(lines[i-1], "export namespace") &&
				(strings.Contains(line, "export namespace") || strings.Contains(line, "export type")) {
				b.WriteByte('\n')
			}
		}
		b.WriteString(line)
	}

	return b.String()
}

func format(node *block, depth int, lines *[]string) {
	for _, key := range node.keys {
		child := node.children[key]
		if child.text != "" {
			*lines = append(*lines, indentBy(docblock(child.meta)+child.text, depth))
		}
		if len(child.keys) > 0 {
			*lines = append(*lines, indentBy("export namespace "+SafeMethod(key, "_")+" {", depth))
			format(child, depth+1, lines)
			*lines = append(*lines, indentBy("}", depth))
		}
	}
}

func indentBy(s string, depth int) string {
	if depth == 0 {
		return s
	}
	prefix := strings.Repeat("    ", depth)

	return prefix + strings.ReplaceAll(s, "\n", "\n"+prefix)
}

// namespaceOf is the dotted namespace of a Go import path, such as
// app.models for app/models.
func namespaceOf(importPath string) string {
	segments := strings.Split(importPath, "/")
	for i, segment := range segments {
		segments[i] = SafeMethod(strings.ReplaceAll(segment, ".", "_"), "_")
	}

	return strings.Join(segments, ".")
}

// resolve replaces a type's references to declarations with their names
// in types.d.ts.
func resolve(ts string) string {
	return source.Refs(ts, func(importPath, name string) string {
		return namespaceOf(importPath) + "." + name
	})
}

// roots returns the top-level namespaces a type refers to, which a file
// outside types.d.ts imports.
func roots(ts string) []string {
	var names []string
	source.Refs(ts, func(importPath, _ string) string {
		root, _, _ := strings.Cut(namespaceOf(importPath), ".")
		if !slices.Contains(names, root) {
			names = append(names, root)
		}

		return ""
	})
	if strings.Contains(ts, "Inertia.") && !slices.Contains(names, "Inertia") {
		names = append(names, "Inertia")
	}
	slices.Sort(names)

	return names
}

func seeLines(see, path string, line int) []string {
	return []string{"@see " + see, "@see " + path + ":" + strconv.Itoa(line)}
}

// handlerKey is how [source.Types] names a handler: its import path, its
// receiver, and its name, such as app/handlers/settings.Profile.Edit.
func handlerKey(handler string) string {
	name, ok := source.ParseName(handler)
	if !ok || len(name.Literals) > 0 {
		return ""
	}
	if name.Receiver != "" {
		return name.ImportPath + "." + name.Receiver + "." + name.Function
	}

	return name.ImportPath + "." + name.Function
}

// renderTypes returns types.d.ts, the enums' files, and the files of
// Inertia, broadcasting, and Vite, keyed by their path under Base.
func renderTypes(routes []Route, options Options) map[string]string {
	t := options.Types
	files := map[string]string{}
	var ns namespaced

	for _, d := range t.Decls {
		text := "export type " + d.Name + " = " + resolve(d.Type)
		// A type's doc comment comes first, as the Rust version writes it.
		b := ns.add(namespaceOf(d.ImportPath)+"."+d.Name, text)
		b.meta = append(slices.Clone(d.Doc), b.meta...)
		b.see(seeLines(d.See, d.Path, d.Line)...)
		if d.Enum != nil && !options.SkipEnums {
			files[strings.Join(strings.Split(namespaceOf(d.ImportPath), "."), "/")+"/"+d.Name+".ts"] = enumFile(d)
		}
	}
	for _, e := range t.Events {
		if strings.Contains(e.Name, `\`) {
			ns.add(strings.ReplaceAll(e.Name, `\`, "."), "export type "+e.Name[strings.LastIndexByte(e.Name, '\\')+1:]+" = "+resolve(e.Payload))
		}
	}

	shared := "Inertia.SharedData"
	if t.Shared != "" {
		ns.add("Inertia.SharedData", "export type SharedData = "+resolve(t.Shared))
		files["inertia-config.d.ts"] = inertiaConfig(t)
	}

	pages := map[string][]source.Page{}
	for _, p := range t.Pages {
		pages[p.See] = append(pages[p.See], p)
	}
	type request struct {
		route      Route
		key, input string
	}
	var requests []request
	seen := map[string]bool{}
	for _, route := range routes {
		id := route.Controller + ":" + route.Method
		if seen[id] {
			continue
		}
		seen[id] = true
		key := handlerKey(route.See)
		namespace := strings.Trim(route.Namespace+"."+upperFirst(route.Method), ".")
		if !route.HasController {
			namespace = "Closure." + route.Method
		}
		meta := seeLines(route.See, route.Path, route.Line)

		var responses []string
		for _, page := range pages[key] {
			path, name := pagePath(page.Component)
			props := shared
			if t.Shared == "" {
				props = "Record<string, unknown>"
			}
			if page.Props != "" {
				props = shared + " & " + resolve(page.Props)
				if t.Shared == "" {
					props = resolve(page.Props)
				}
			}
			ns.add(path, "export type "+name+" = "+props).see(meta...)
			if route.HasController && !slices.Contains(responses, path) {
				responses = append(responses, path)
			}
		}
		if len(responses) > 0 {
			ns.add(namespace+".Response", "export type Response = "+strings.Join(responses, " | ")).see(meta...)
		}
		requests = append(requests, request{route: route, key: namespace + ".Request", input: t.Requests[key]})
	}
	// Requests follow the responses, as PHP writes them after.
	for _, r := range requests {
		ns.add(r.key, "export type Request = "+cmp.Or(resolve(r.input), "Record<string, unknown>")).see(seeLines(r.route.See, r.route.Path, r.route.Line)...)
	}

	if len(ns.root.keys) > 0 {
		files["types.d.ts"] = ns.String()
	}
	if len(t.Channels) > 0 {
		files["broadcast-channels.ts"] = broadcastChannels(t.Channels)
	}
	if len(t.Events) > 0 {
		files["broadcast-events.ts"] = broadcastEvents(t.Events)
		if options.Echo {
			files["echo-broadcast-events.d.ts"] = echoEvents(t.Events)
		}
	}
	if env := viteEnv(options.Env); env != "" {
		files["vite-env.d.ts"] = env
	}

	return files
}

// studly matches Laravel's Str::studly.
func studly(s string) string {
	words := strings.Fields(strings.NewReplacer("-", " ", "_", " ").Replace(s))
	for i, word := range words {
		words[i] = upperFirst(word)
	}

	return strings.Join(words, "")
}

// pagePath returns where types.d.ts declares an Inertia component's props,
// such as Inertia.Pages.Settings.Profile, and the type's name.
func pagePath(component string) (string, string) {
	parts := strings.Split(strings.ReplaceAll(component, "::", "/"), "/")
	for i, part := range parts {
		parts[i] = studly(part)
	}
	last := parts[len(parts)-1]

	return "Inertia.Pages." + strings.Join(parts, "."), studly(last[strings.LastIndexByte(last, '.')+1:])
}

// enumFile writes an enum's constants as PHP Wayfinder's Enums converter
// does.
func enumFile(d source.Decl) string {
	var lines []string
	var obj []string
	for _, c := range d.Enum {
		if reserved[c.Name] {
			obj = append(obj, quoteKey(c.Name)+": "+c.Value)

			continue
		}
		lines = append(lines, "export const "+c.Name+" = "+c.Value)
		obj = append(obj, c.Name)
	}
	if len(lines) > 0 {
		lines = append(lines, "")
	}
	value := "{}"
	if len(obj) > 0 {
		value = "{ " + strings.Join(obj, ", ") + " }"
	}
	lines = append(lines,
		docblock(seeLines(d.See, d.Path, d.Line))+"export const "+d.Name+" = "+value+" as const",
		"",
		"export default "+d.Name,
	)

	return strings.Join(lines, "\n")
}

// inertiaConfig declares the shared props for Inertia's page props, as PHP
// Wayfinder's InertiaSharedData converter does.
func inertiaConfig(t source.Types) string {
	body := " sharedPageProps: " + resolve(t.Shared)
	if t.AllErrors {
		body += ", errorValueType: string[]"
	}
	head := `import "@inertiajs/core";`
	if names := roots(t.Shared); len(names) > 0 {
		head += "\nimport { " + strings.Join(names, ", ") + ` } from "./types";`
	}

	return head + "\n\ndeclare module '@inertiajs/core' {\n    export interface InertiaConfig {\n    " + body + " \n    }\n}"
}

// viteEnv declares the VITE_ variables, as PHP Wayfinder's
// EnvironmentVariables converter does.
func viteEnv(vars []EnvVariable) string {
	var lines []string
	for _, v := range vars {
		if !strings.HasPrefix(v.Key, "VITE_") {
			continue
		}
		lines = append(lines, "    readonly "+v.Key+": "+envType(v.Value))
	}
	if len(lines) == 0 {
		return ""
	}

	return "/// <reference types=\"vite/client\" />\n\ninterface ImportMetaEnv {\n" + strings.Join(lines, "\n") +
		"\n}\n\ninterface ImportMeta {\n    readonly env: ImportMetaEnv\n}"
}

var numeric = regexp.MustCompile(`^\s*[+-]?(\d+(\.\d*)?|\.\d+)([eE][+-]?\d+)?\s*$`)

// envType is the type of a value as Ranger reads it: empty is null, and a
// numeric string is a number.
func envType(value string) string {
	switch {
	case value == "":
		return "null"
	case numeric.MatchString(value):
		return "number"
	}

	return "string"
}

var channelParameter = regexp.MustCompile(`\{([^}]+)\}`)

// templateLiteral escapes s for a template literal, as
// TypeScript::escapeTemplateLiteral does.
func templateLiteral(s string) string {
	return strings.NewReplacer(`\`, `\\`, "`", "\\`", "${", `\${`).Replace(s)
}

// channelEntry is a segment of the channels' names, as the BroadcastChannels
// converter undots them.
type channelEntry struct {
	params   []string
	name     string
	hasMeta  bool
	keys     []string
	children map[string]*channelEntry
}

func (e *channelEntry) child(key string) *channelEntry {
	if e.children == nil {
		e.children = map[string]*channelEntry{}
	}
	c, ok := e.children[key]
	if !ok {
		c = &channelEntry{}
		e.children[key] = c
		e.keys = append(e.keys, key)
	}

	return c
}

// broadcastChannels writes the channels' names as PHP Wayfinder's
// BroadcastChannels converter does.
func broadcastChannels(channels []string) string {
	types := make([]string, len(channels))
	root := &channelEntry{}
	for i, name := range channels {
		types[i] = "`" + channelParameter.ReplaceAllLiteralString(templateLiteral(name), "${string | number}") + "`"

		parts := strings.Split(name, ".")
		chain := map[string][]string{}
		var params []string
		for j := len(parts) - 1; j >= 0; j-- {
			if m := channelParameter.FindStringSubmatch(parts[j]); m != nil {
				params = append(params, m[1])
				continue
			}
			slices.Reverse(params)
			chain[parts[j]] = params
			params = nil
		}
		node := root
		for _, part := range parts {
			params, ok := chain[part]
			if !ok {
				continue
			}
			node = node.child(part)
			node.params, node.name, node.hasMeta = params, name, true
		}
	}

	entries := make([]string, len(root.keys))
	for i, key := range root.keys {
		entries[i] = channelChain(root.children[key], key)
	}

	return "export type BroadcastChannel = " + strings.Join(types, " | ") +
		"\n\nexport const BroadcastChannels = { " + strings.Join(entries, ", ") + " }"
}

func channelChain(e *channelEntry, key string) string {
	params := make([]string, len(e.params))
	for i, p := range e.params {
		params[i] = p + ": string | number"
	}
	if len(e.keys) == 0 {
		value := "`" + strings.ReplaceAll(templateLiteral(e.name), "{", "${") + "` as const"
		if len(params) == 0 {
			return quoteKey(key) + ": " + value
		}

		return quoteKey(key) + ": (" + strings.Join(params, ", ") + ") => " + value
	}
	nested := make([]string, len(e.keys))
	for i, k := range e.keys {
		nested[i] = channelChain(e.children[k], k)
	}
	object := "{ " + strings.Join(nested, ", ") + " }"
	if len(params) == 0 {
		return quoteKey(key) + ": " + object
	}

	return quoteKey(key) + ": (" + strings.Join(params, ", ") + ") => (" + object + ")"
}

// eventGroup is one name events broadcast as, nested by its dots.
type eventGroup struct {
	events   []source.Event
	keys     []string
	children map[string]*eventGroup
}

// broadcastEvents writes the events' names as PHP Wayfinder's
// BroadcastEvents converter does.
func broadcastEvents(events []source.Event) string {
	var names []string
	root := &eventGroup{}
	for _, e := range events {
		if !slices.Contains(names, e.Name) {
			names = append(names, e.Name)
		}
		node := root
		for part := range strings.SplitSeq(strings.ReplaceAll(e.Name, `\`, "."), ".") {
			if node.children == nil {
				node.children = map[string]*eventGroup{}
			}
			child, ok := node.children[part]
			if !ok {
				child = &eventGroup{}
				node.children[part] = child
				node.keys = append(node.keys, part)
			}
			node = child
		}
		node.events = append(node.events, e)
	}

	literals := make([]string, 0, len(names))
	for _, name := range names {
		if name != "" {
			literals = append(literals, quote("."+name))
		}
	}

	return "export type BroadcastEvent = " + strings.Join(literals, " | ") +
		"\n\nexport const BroadcastEvents = " + eventObject(root) + " as const"
}

func eventObject(g *eventGroup) string {
	var o object
	for _, key := range g.keys {
		child := g.children[key]
		if len(child.events) > 0 {
			var meta []string
			for _, e := range child.events {
				meta = append(meta, seeLines(e.See, e.Path, e.Line)...)
			}
			o.set(pair{key: key, value: quote("." + child.events[0].Name), hasValue: true, doc: meta})

			continue
		}
		o.value(key, eventObject(child))
	}

	return o.String()
}

// echoEvents declares the events' payloads for Echo's React and Vue
// adapters, as PHP Wayfinder does.
func echoEvents(events []source.Event) string {
	var lines []string
	var seen []string
	var payloads string
	for _, e := range events {
		if slices.Contains(seen, e.Name) {
			continue
		}
		seen = append(seen, e.Name)
		lines = append(lines, quoteKey("."+e.Name)+": "+resolve(e.Payload))
		payloads += e.Payload
	}

	var head []string
	if names := roots(payloads); len(names) > 0 {
		head = append(head, "import { "+strings.Join(names, ", ")+` } from "./types";`, "")
	}

	return strings.Join(append(head,
		"declare global {",
		"interface Events {\n"+strings.Join(lines, "\n")+"\n}",
		"}",
		"",
		"export {};",
	), "\n")
}

// ReadEnv returns the variables of basePath's .env file, then those only
// its .env.example lists, so a build without a .env still declares them.
func ReadEnv(basePath string) []EnvVariable {
	var vars []EnvVariable
	seen := map[string]bool{}
	for _, name := range []string{".env", ".env.example"} {
		data, err := os.ReadFile(filepath.Join(basePath, name))
		if err != nil {
			continue
		}
		for line := range strings.Lines(string(data)) {
			line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "export "))
			key, value, ok := strings.Cut(line, "=")
			key = strings.TrimSpace(key)
			if !ok || key == "" || strings.HasPrefix(key, "#") || seen[key] {
				continue
			}
			seen[key] = true
			value = envValue(value)
			// ${NAME} takes an earlier variable's value, as phpdotenv does.
			value = envReference.ReplaceAllStringFunc(value, func(ref string) string {
				name := envReference.FindStringSubmatch(ref)[1]
				for _, v := range vars {
					if v.Key == name {
						return v.Value
					}
				}

				return ""
			})
			vars = append(vars, EnvVariable{Key: key, Value: value})
		}
	}

	return vars
}

var envReference = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// envValue unquotes a value and drops a trailing comment.
func envValue(value string) string {
	value = strings.TrimSpace(value)
	if len(value) > 1 && (value[0] == '"' || value[0] == '\'') {
		if end := strings.IndexByte(value[1:], value[0]); end >= 0 {
			return value[1 : end+1]
		}
	}
	if i := strings.Index(value, " #"); i >= 0 {
		value = value[:i]
	}

	return strings.TrimSpace(value)
}

// UsesEcho reports whether basePath's package.json depends on Echo's React
// or Vue adapter.
func UsesEcho(basePath string) bool {
	data, err := os.ReadFile(filepath.Join(basePath, "package.json"))
	if err != nil {
		return false
	}
	var manifest struct {
		Dependencies    map[string]string `json:"dependencies"`
		DevDependencies map[string]string `json:"devDependencies"`
	}
	if json.Unmarshal(data, &manifest) != nil {
		return false
	}
	for _, name := range []string{"@laravel/echo-vue", "@laravel/echo-react"} {
		if _, ok := manifest.Dependencies[name]; ok {
			return true
		}
		if _, ok := manifest.DevDependencies[name]; ok {
			return true
		}
	}

	return false
}
