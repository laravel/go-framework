package wayfinder

import (
	"strconv"
	"strings"
)

// routeMethod writes one route's functions, as PHP Wayfinder's RouteMethod
// does.
type routeMethod struct {
	route    Route
	withForm bool
	named    bool
	// related are the routes that share the handler, when there are several.
	related []Route

	name                               string
	argsParam, optionsParam, parsedArg string
	allOptional                        bool
	argTypes                           []string
	// doc is the docblock above each of the route's functions.
	doc string
	// components are the Inertia components the route's handler renders,
	// when its definition names them.
	components []string
}

func newRouteMethod(route Route, withForm, named bool, related []Route, tmpKey *string) *routeMethod {
	m := &routeMethod{route: route, withForm: withForm, named: named, related: related, components: route.Components}
	m.name = SafeMethod(m.jsMethod(route), "Method")
	if tmpKey != nil {
		m.name = m.tmpMethod(route, *tmpKey)
	}
	m.allOptional = true
	for _, p := range route.Parameters {
		m.allOptional = m.allOptional && p.Optional
	}
	m.argsParam, m.optionsParam, m.parsedArg = "args", "options", "parsedArgs"
	switch m.name {
	case "args":
		m.argsParam = "routeArgs"
	case "options":
		m.optionsParam = "routeOptions"
	case "parsedArgs":
		m.parsedArg = "routeParsedArgs"
	}
	m.doc = docblock(m.meta())

	return m
}

func (m *routeMethod) jsMethod(route Route) string {
	switch {
	case m.named:
		return route.Name[strings.LastIndexByte(route.Name, '.')+1:]
	case route.Invokable:
		return route.Controller[strings.LastIndexByte(route.Controller, '\\')+1:]
	default:
		return route.Method
	}
}

func (m *routeMethod) tmpMethod(route Route, key string) string {
	return m.jsMethod(route) + xxh128(key)
}

// computed returns the name the route's function is exported under in its
// file's default export, and its JavaScript name.
func (m *routeMethod) computed() (key, name string) {
	if m.named {
		return m.route.Name[strings.LastIndexByte(m.route.Name, '.')+1:], m.name
	}

	return m.route.Method, m.name
}

func (m *routeMethod) exported() bool { return m.named || !m.route.Invokable }

func (m *routeMethod) hasParameters() bool { return len(m.route.Parameters) > 0 }

func (m *routeMethod) controllerMethod() string {
	if len(m.related) > 1 {
		return m.multiRoute()
	}

	parts := []string{m.base(), m.definition(), m.url()}
	for _, verb := range m.route.Verbs {
		parts = append(parts, m.verbMethod(verb))
	}
	parts = append(parts, m.withComponent(""))
	if m.withForm {
		parts = append(parts, m.formVariant())
		for _, verb := range m.route.Verbs {
			parts = append(parts, m.doc+m.name+"Form."+verb.Actual+" = "+m.formFunction(verb).String())
		}
	} else {
		parts = append(parts, "")
	}
	if m.withForm {
		parts = append(parts, m.withComponent("Form"))
	} else {
		parts = append(parts, "")
	}
	if m.withForm {
		parts = append(parts, m.name+".form = "+m.name+"Form")
	} else {
		parts = append(parts, "")
	}
	for i, part := range parts {
		parts[i] = strings.TrimSpace(part)
	}

	return strings.Join(parts, "\n\n")
}

func (m *routeMethod) multiRoute() string {
	uris := map[string]int{}
	for _, route := range m.related {
		uris[route.URI]++
	}
	keys := make([]string, len(m.related))
	for i, route := range m.related {
		keys[i] = route.URI
		if uris[route.URI] > 1 {
			keys[i] = verbPrefixedURI(route)
		}
	}

	output := make([]string, 0, len(m.related)+1)
	var obj object
	for i, route := range m.related {
		output = append(output, newRouteMethod(route, m.withForm, m.named, nil, &keys[i]).controllerMethod())
		obj.value(keys[i], m.tmpMethod(route, keys[i]))
	}
	declaration := "const " + m.name + " = " + obj.String()
	if m.exported() {
		declaration = "export " + declaration
	}

	return strings.Join(append(output, declaration), "\n\n")
}

func verbPrefixedURI(route Route) string {
	hasGet := false
	for _, verb := range route.Verbs {
		hasGet = hasGet || verb.Actual == "get"
	}
	verbs := make([]string, 0, len(route.Verbs))
	for _, verb := range route.Verbs {
		if !hasGet || verb.Actual != "head" {
			verbs = append(verbs, verb.Actual)
		}
	}

	return strings.Join(verbs, "|") + " " + route.URI
}

func (m *routeMethod) meta() []string {
	var meta []string
	switch {
	case m.route.See != "":
		meta = append(meta, "@see "+m.route.See)
	case !strings.Contains(m.route.Controller, `\Closure`):
		controller := m.route.Controller
		if !strings.HasPrefix(controller, `\`) {
			controller = `\` + controller
		}
		meta = append(meta, "@see "+controller+"::"+m.route.Method)
	}
	meta = append(meta, "@see "+m.route.Path+":"+strconv.Itoa(m.route.Line))
	for _, p := range m.route.Parameters {
		if p.Default != nil {
			meta = append(meta, "@param "+p.Name+" - Default: "+*p.Default)
		}
	}

	return append(meta, `@route "`+m.route.URI+`"`)
}

// args returns the arguments every function of the route takes.
func (m *routeMethod) args() []argument {
	var args []argument
	if m.hasParameters() {
		args = append(args, argument{m.argsParam, m.collectArgTypes(), m.allOptional})
	}

	return append(args, argument{m.optionsParam, []string{"RouteQueryOptions"}, true})
}

func (m *routeMethod) urlArgs() string {
	if m.hasParameters() {
		return m.argsParam + ", " + m.optionsParam
	}

	return m.optionsParam
}

func (m *routeMethod) collectArgTypes() []string {
	if m.argTypes != nil {
		return m.argTypes
	}

	var obj typeObject
	var tuple []string
	var types []string
	paramTypeObject := ""
	for _, p := range m.route.Parameters {
		types = p.Types
		base := append([]string(nil), p.Types...)
		if p.Key != "" {
			paramTypeObject = typeObject{{key: p.Key, value: union(p.KeyTypes), hasValue: true}}.String()
			base = append(base, paramTypeObject)
		}
		tuple = append(tuple, SafeMethod(p.Name, "Param")+": "+strings.Join(base, " | "))
		obj = append(obj, pair{key: p.Name, value: union(base), optional: p.Optional, hasValue: true})
	}

	m.argTypes = []string{obj.String(), "[ " + strings.Join(tuple, ", ") + " ]"}
	if len(m.route.Parameters) == 1 {
		m.argTypes = append(m.argTypes, types...)
		if paramTypeObject != "" {
			m.argTypes = append(m.argTypes, paramTypeObject)
		}
	}

	return m.argTypes
}

func (m *routeMethod) base() string {
	first := m.route.Verbs[0].Actual
	body := object{}
	body.value("url", m.name+".url("+m.urlArgs()+")")
	body.set(pair{key: "method", value: first, quoted: true, hasValue: true})

	fn := arrow{name: m.name, export: m.exported(), args: m.args(), returnType: `RouteDefinition<"` + first + `">`, body: body.String()}

	return m.doc + fn.String()
}

func (m *routeMethod) definition() string {
	verbs := make([]string, len(m.route.Verbs))
	for i, verb := range m.route.Verbs {
		verbs[i] = verb.Actual
	}
	list := jsonList(verbs)

	def := object{satisfies: "RouteDefinition<" + list + ">"}
	def.value("methods", list)
	def.set(pair{key: "url", value: m.route.URI, quoted: true, hasValue: true})
	switch len(m.components) {
	case 0:
	case 1:
		def.set(pair{key: "component", value: m.components[0], quoted: true, hasValue: true})
		def.satisfies = "RouteDefinition<" + list + ", string>"
	default:
		entries := make([]string, len(m.components))
		for i, c := range m.components {
			entries[i] = pair{key: c, value: c, quoted: true, hasValue: true}.entry(true)
		}
		def.value("component", "{ "+strings.Join(entries, ", ")+" }")
		def.satisfies = "RouteDefinition<" + list + ", Record<string, string>>"
	}

	return m.name + ".definition = " + def.String()
}

func (m *routeMethod) url() string {
	var body []string
	a := m.argsParam
	if m.hasParameters() {
		params := m.route.Parameters
		if len(params) == 1 {
			p := params[0]
			body = append(body, "if (typeof "+a+` === "string" || typeof `+a+` === "number") {`+"\n    "+a+" = { "+p.Name+": "+a+" }\n}")
			if p.Key != "" {
				value := a + "." + p.Key
				if p.NullableKey {
					value = "requireParameter(" + value + `, "` + p.Name + `")`
				}
				body = append(body, "if (typeof "+a+` === "object" && !Array.isArray(`+a+`) && "`+p.Key+`" in `+a+") {\n    "+a+" = { "+p.Name+": "+value+" }\n}")
			}
		}

		var array object
		for i, p := range params {
			array.value(p.Name, a+"["+strconv.Itoa(i)+"]")
		}
		body = append(body, "if (Array.isArray("+a+")) {\n    "+a+" = "+array.String()+"\n}")
		body = append(body, a+" = applyUrlDefaults("+a+")")

		var optional []string
		for _, p := range params {
			if p.Optional {
				optional = append(optional, p.Name)
			}
		}
		if len(optional) > 0 {
			body = append(body, "validateParameters("+a+", "+jsonList(optional)+")")
		}

		opt := ""
		if m.allOptional {
			opt = "?"
		}
		var parsed object
		for _, p := range params {
			value := a + opt + "." + p.Name
			if p.Key != "" {
				value = "typeof " + a + opt + "." + p.Name + ` === "object" ? ` + a + "." + p.Name + "." + p.Key + " : " + a + opt + "." + p.Name
			}
			if p.Default != nil {
				value = "(" + value + ") ?? " + quote(*p.Default)
			}
			if p.NullableKey {
				value = "requireParameter(" + value + `, "` + p.Name + `")`
			}
			parsed.value(p.Name, value)
		}
		body = append(body, "const "+m.parsedArg+" = "+parsed.String())
	}

	ret := "return " + m.name + ".definition.url"
	if m.hasParameters() {
		var replace []string
		for _, p := range m.route.Parameters {
			opt, fallback := "", ""
			if p.Optional {
				opt, fallback = "?", " ?? ''"
			}
			replace = append(replace, indent(`.replace("`+p.Placeholder+`", `+m.parsedArg+"."+p.Name+opt+".toString()"+fallback+")"))
		}
		replace = append(replace, indent(`.replace(/\/+$/, "")`))
		ret += "\n" + strings.Join(replace, "\n")
	}
	body = append(body, ret+" + queryParams("+m.optionsParam+")")

	fn := arrow{args: m.args(), body: strings.Join(body, "\n\n")}

	return m.doc + m.name + ".url = " + fn.String()
}

func (m *routeMethod) verbMethod(verb Verb) string {
	body := object{}
	body.value("url", m.name+".url("+m.urlArgs()+")")
	body.set(pair{key: "method", value: verb.Actual, quoted: true, hasValue: true})
	fn := arrow{args: m.args(), returnType: `RouteDefinition<"` + verb.Actual + `">`, body: body.String()}

	return m.doc + m.name + "." + verb.Actual + " = " + fn.String()
}

func (m *routeMethod) formFunction(verb Verb) *arrow {
	var urlArgs []string
	if m.hasParameters() {
		urlArgs = append(urlArgs, m.argsParam)
	}
	if verb.FormSafe == verb.Actual {
		urlArgs = append(urlArgs, m.optionsParam)
	} else {
		urlArgs = append(urlArgs, `formSafeOptions("`+strings.ToLower(verb.Actual)+`", `+m.optionsParam+")")
	}

	body := object{}
	body.value("action", m.name+".url("+strings.Join(urlArgs, ", ")+")")
	body.set(pair{key: "method", value: verb.FormSafe, quoted: true, hasValue: true})

	return &arrow{args: m.args(), returnType: `RouteFormDefinition<"` + verb.FormSafe + `">`, body: body.String()}
}

// withComponent returns the withComponent variant of the route's function,
// or of its form variant when suffix is Form, which adds the component the
// route renders, as PHP Wayfinder writes it when the definition names it.
func (m *routeMethod) withComponent(suffix string) string {
	if len(m.components) == 0 {
		return ""
	}
	var args []argument
	component := "component: " + quote(m.components[0])
	if len(m.components) > 1 {
		quoted := make([]string, len(m.components))
		for i, c := range m.components {
			quoted[i] = quote(c)
		}
		args = append(args, argument{"component", []string{strings.Join(quoted, " | ")}, false})
		component = "component"
	}
	args = append(args, m.args()...)

	var call []string
	if m.hasParameters() {
		call = append(call, m.argsParam)
	}
	switch verb := m.route.Verbs[0]; {
	case suffix == "" || verb.FormSafe == verb.Actual:
		call = append(call, m.optionsParam)
	default:
		call = append(call, `formSafeOptions("`+strings.ToLower(verb.Actual)+`", `+m.optionsParam+")")
	}
	fn := arrow{args: args, body: "{ ..." + m.name + suffix + "(" + strings.Join(call, ", ") + "), " + component + " }"}

	return m.doc + m.name + suffix + ".withComponent = " + fn.String()
}

func (m *routeMethod) formVariant() string {
	return m.doc + "const " + m.name + "Form = " + m.formFunction(m.route.Verbs[0]).String()
}
